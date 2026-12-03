package core

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"handful/internal/db"
)

// Limits for the files of one message. Claude Code shrinks a large image to
// fit the model, so these limits only bound storage and request size.
const (
	MaxMedia       = 4
	MaxImageBytes  = 10 << 20
	MaxVideoBytes  = 50 << 20
	MaxPDFBytes    = 25 << 20
	MaxOfficeBytes = 25 << 20
	MaxTextBytes   = 5 << 20
	MaxMediaBytes  = 100 << 20 // all files of one message together
	maxFileNameLen = 120       // characters of a display name
)

// FileKind is how a bot reads an attached file and how the chat shows it.
type FileKind int

const (
	FileImage FileKind = iota
	FileVideo
	FilePDF
	FileText
	FileOffice
)

// fileType is a type of file that a message can carry: its kind, the
// extension of its stored file, the content type it is served with, and the
// size limit of one file.
type fileType struct {
	kind        FileKind
	ext         string
	contentType string
	limit       int
}

// mediaTypes are the images and videos, which the server tells by sniffing
// the content.
var mediaTypes = []fileType{
	{FileImage, ".png", "image/png", MaxImageBytes},
	{FileImage, ".jpg", "image/jpeg", MaxImageBytes},
	{FileImage, ".gif", "image/gif", MaxImageBytes},
	{FileImage, ".webp", "image/webp", MaxImageBytes},
	{FileVideo, ".mp4", "video/mp4", MaxVideoBytes},
	{FileVideo, ".webm", "video/webm", MaxVideoBytes},
	{FileVideo, ".mov", "video/quicktime", MaxVideoBytes},
}

var pdfType = fileType{FilePDF, ".pdf", "application/pdf", MaxPDFBytes}

// officeTypes are the docx, xlsx and pptx files, which the server tells by the
// entry names of their ZIP central directory.
var officeTypes = []fileType{
	{FileOffice, ".docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", MaxOfficeBytes},
	{FileOffice, ".xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", MaxOfficeBytes},
	{FileOffice, ".pptx", "application/vnd.openxmlformats-officedocument.presentationml.presentation", MaxOfficeBytes},
}

// textExts are the extensions of the text and code files. Content cannot tell
// them apart, so the name's extension decides. Every one is served as plain
// text, so that no extension makes a browser run the file.
var textExts = strings.Fields("txt md log csv tsv json jsonl yaml yml toml ipynb go py js mjs cjs ts tsx jsx java kt swift c h cc cpp hpp cs rb rs php sh bash zsh sql css scss lua r scala dart")

// storedTypes maps the extension of a stored file to its type.
var storedTypes = func() map[string]fileType {
	types := map[string]fileType{pdfType.ext: pdfType}
	for _, t := range append(mediaTypes, officeTypes...) {
		types[t.ext] = t
	}
	for _, ext := range textExts {
		types["."+ext] = fileType{FileText, "." + ext, "text/plain; charset=utf-8", MaxTextBytes}
	}
	return types
}()

// mediaFile is the content of a file for a message. label names it in
// errors; name is its display name.
type mediaFile struct {
	label string
	name  string
	data  []byte
}

// sniffMedia returns the content type of a media file.
func sniffMedia(data []byte) string {
	// net/http knows an MP4 file only by an "mp4" brand. A QuickTime movie,
	// such as a screen recording or a phone video, has the brand "qt  ".
	if len(data) >= 12 && string(data[4:8]) == "ftyp" && string(data[8:12]) == "qt  " {
		return "video/quicktime"
	}
	return http.DetectContentType(data)
}

// typeOf decides the type of a file. The checks run in this order, and the
// first match decides: an image or a video by its content, a PDF by its
// content, an Office file by its ZIP entry names, then a text or code file by
// the extension of its name. So a PDF named notes.txt is a PDF.
func typeOf(f mediaFile) (fileType, error) {
	sniffed := sniffMedia(f.data)
	for _, t := range mediaTypes {
		if t.contentType == sniffed {
			return t, nil
		}
	}
	if bytes.HasPrefix(f.data, []byte("%PDF-")) {
		return pdfType, nil
	}
	ext, err := officeExt(f.label, f.data)
	if err != nil {
		return fileType{}, err
	}
	if ext != "" {
		return storedTypes[ext], nil
	}
	t, ok := storedTypes[strings.ToLower(filepath.Ext(f.name))]
	if !ok || t.kind != FileText {
		return fileType{}, notAttachable(f.label)
	}
	if !utf8.Valid(f.data) || bytes.ContainsRune(f.data, 0) {
		return fileType{}, invalid("%s is not UTF-8 text; save it as UTF-8 and attach it again", f.label)
	}
	return t, nil
}

// notAttachable is the error for a file that matches no accepted kind.
func notAttachable(label string) error {
	return invalid("%s is not a file type Handful can attach: attach an image (PNG, JPEG, GIF, WebP), a video (MP4, WebM, QuickTime), a PDF, a text or code file, or a docx, xlsx or pptx file", label)
}

// displayName is the name a file is shown with: the part after the last / or
// \, without control characters, cut before its extension to maxFileNameLen
// characters. It is never used as a path.
func displayName(raw string) string {
	base := raw[strings.LastIndexAny(raw, `/\`)+1:]
	name := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, base)
	runes := []rune(name)
	ext := []rune(filepath.Ext(name))
	if len(ext) >= maxFileNameLen {
		ext = nil
	}
	stem := runes[:len(runes)-len(ext)]
	return string(stem[:min(len(stem), maxFileNameLen-len(ext))]) + string(ext)
}

// savedFiles are the files of a message in the order they were attached: the
// stored file names in MediaDir, and each file's display name and size in
// bytes. An entry stored before names were kept has only media.
type savedFiles struct {
	Media []string `json:"media,omitempty"`
	Names []string `json:"names,omitempty"`
	Sizes []int    `json:"sizes,omitempty"`
}

// addTo puts the files into a message body.
func (f savedFiles) addTo(body map[string]any) {
	if len(f.Media) == 0 {
		return
	}
	body["media"], body["names"], body["sizes"] = f.Media, f.Names, f.Sizes
}

// userBody is the body of a user entry.
type userBody struct {
	Text string `json:"text"`
	savedFiles
	Answers []string `json:"answers,omitempty"` // the questions (entry ids) it answers
}

// MediaDir holds the files of messages.
func (s *Service) MediaDir() string { return filepath.Join(s.dataDir, "media") }

// saveMedia checks the files and writes them to MediaDir. If it fails, it
// removes the files it wrote.
func (s *Service) saveMedia(files []mediaFile) (savedFiles, error) {
	if len(files) > MaxMedia {
		return savedFiles{}, invalid("a message can carry at most %d files", MaxMedia)
	}
	types := make([]fileType, len(files))
	total := 0
	for i, f := range files {
		t, err := typeOf(f)
		if err != nil {
			return savedFiles{}, err
		}
		if len(f.data) > t.limit {
			return savedFiles{}, invalid("%s is larger than %d MB", f.label, t.limit>>20)
		}
		types[i] = t
		total += len(f.data)
	}
	if total > MaxMediaBytes {
		return savedFiles{}, invalid("the files of a message are larger than %d MB together", MaxMediaBytes>>20)
	}
	var saved savedFiles
	for i, f := range files {
		saved.Media = append(saved.Media, uuid.NewString()+types[i].ext)
		saved.Names = append(saved.Names, f.name)
		saved.Sizes = append(saved.Sizes, len(f.data))
		if err := os.WriteFile(filepath.Join(s.MediaDir(), saved.Media[i]), f.data, 0o600); err != nil {
			return savedFiles{}, errors.Join(fmt.Errorf("save %s: %w", f.label, err), s.removeMedia(saved.Media))
		}
	}
	return saved, nil
}

// Upload is a file that the user sends with a message. Name is the file's
// name on the user's device, or "" from a client that sends no names.
type Upload struct {
	Name string
	Data []byte
}

// uploadedMedia names each file by its display name. A file with no name is
// "file 1", "file 2", ... by its place in the message.
func uploadedMedia(uploads []Upload) []mediaFile {
	files := make([]mediaFile, len(uploads))
	for i, u := range uploads {
		name := displayName(u.Name)
		if name == "" {
			name = fmt.Sprintf("file %d", i+1)
		}
		files[i] = mediaFile{label: name, name: name, data: u.Data}
	}
	return files
}

// saveBotFiles stores files that a bot shares with a message. workspace is
// where the bot works in the turn: its own workspace or its team's folder. A
// relative path is in workspace. A file must be, after symlinks, in
// workspace, the media folder or a temp folder, so that a misled bot cannot
// post the user's own files; the content must be a file type a message can
// carry, within the limits. A file's display name is the base name of its path.
func (s *Service) saveBotFiles(workspace string, paths []string) (savedFiles, error) {
	if len(paths) > MaxMedia {
		return savedFiles{}, invalid("a message can carry at most %d files", MaxMedia)
	}
	files := make([]mediaFile, 0, len(paths))
	for _, p := range paths {
		path := p
		if !filepath.IsAbs(path) {
			path = filepath.Join(workspace, path)
		}
		path, err := s.allowedBotFile(workspace, path, p)
		if err != nil {
			return savedFiles{}, err
		}
		data, err := readMediaFile(path, p)
		if err != nil {
			return savedFiles{}, err
		}
		files = append(files, mediaFile{label: p, name: displayName(p), data: data})
	}
	return s.saveMedia(files)
}

// allowedBotFile resolves the symlinks of path and returns it when it lies in
// workspace, the media folder or a temp folder. label names the file in errors.
func (s *Service) allowedBotFile(workspace, path, label string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", invalid("%s does not exist", label)
	}
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", label, err)
	}
	roots := append([]string{workspace, s.MediaDir()}, s.tempDirs...)
	for _, root := range roots {
		root, err := filepath.EvalSymlinks(root)
		if err != nil {
			continue
		}
		if rel, err := filepath.Rel(root, resolved); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return resolved, nil
		}
	}
	return "", invalid("%s is outside your working directory, the media folder and the temp folders; copy it into your working directory first", label)
}

// readMediaFile reads a regular file of at most MaxVideoBytes. label names
// the file in errors.
func readMediaFile(path, label string) ([]byte, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, invalid("%s does not exist", label)
	}
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", label, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", label, err)
	}
	if !info.Mode().IsRegular() {
		return nil, invalid("%s is not a regular file", label)
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxVideoBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", label, err)
	}
	if len(data) > MaxVideoBytes {
		return nil, invalid("%s is larger than %d MB", label, MaxVideoBytes>>20)
	}
	return data, nil
}

// removeMedia deletes stored media files. A file that is already gone is not an error.
func (s *Service) removeMedia(names []string) error {
	var errs []error
	for _, name := range names {
		if err := os.Remove(filepath.Join(s.MediaDir(), name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("remove media file %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// OpenMedia opens a stored file by its name and returns its content
// type. A name that saveMedia cannot create is not found, so the name cannot
// reach outside MediaDir.
func (s *Service) OpenMedia(name string) (*os.File, string, error) {
	ext := filepath.Ext(name)
	t, ok := storedTypes[ext]
	if _, err := uuid.Parse(strings.TrimSuffix(name, ext)); err != nil || !ok {
		return nil, "", notFound("media file", name)
	}
	f, err := os.Open(filepath.Join(s.MediaDir(), name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, "", notFound("media file", name)
	}
	if err != nil {
		return nil, "", fmt.Errorf("open media file %s: %w", name, err)
	}
	return f, t.contentType, nil
}

// Attachment is a file of a message, as a bot reads it.
type Attachment struct {
	Path string // the stored file, in the media folder
	Name string // the display name
	Size int64  // in bytes; -1 when the file is gone
	Kind FileKind
}

// Attachments returns the files of a message from the stored file names in
// mediaDir and their display names. An entry stored before names were kept
// names its files "file 1", "file 2", ...
func Attachments(mediaDir string, media, names []string) []Attachment {
	files := make([]Attachment, len(media))
	for i, file := range media {
		a := Attachment{Path: filepath.Join(mediaDir, file), Name: fmt.Sprintf("file %d", i+1), Size: -1, Kind: storedTypes[filepath.Ext(file)].kind}
		if i < len(names) {
			a.Name = names[i]
		}
		if info, err := os.Stat(a.Path); err == nil {
			a.Size = info.Size()
		}
		files[i] = a
	}
	return files
}

// TurnAttachments returns the files attached to the user message that
// started the turn.
func (s *Service) TurnAttachments(ctx context.Context, botID, turnID string) ([]Attachment, error) {
	raw, err := s.q.GetTurnUserEntryBody(ctx, db.GetTurnUserEntryBodyParams{BotID: botID, TurnID: turnID})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the user message of turn %s: %w", turnID, err)
	}
	var body userBody
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		return nil, fmt.Errorf("decode the user message of turn %s: %w", turnID, err)
	}
	return Attachments(s.MediaDir(), body.Media, body.Names), nil
}
