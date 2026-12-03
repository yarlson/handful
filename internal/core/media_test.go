package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"handful/internal/db"
)

// The first bytes of an MP4 file, a WebM file and a QuickTime movie: enough
// for the type check, which reads only the start of a file.
var (
	testMP4  = []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom")
	testWebM = []byte("\x1a\x45\xdf\xa3\x9f\x42\x86\x81\x01")
	testMOV  = []byte("\x00\x00\x00\x14ftypqt  \x00\x00\x00\x00qt  ")
)

func testPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func userEntryBody(t *testing.T, svc *Service, botID string) (body struct {
	Text  string
	Media []string
	Names []string
	Sizes []int
}, found bool,
) {
	t.Helper()
	entries, err := svc.Entries(context.Background(), botID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Kind == KindUser {
			if err := json.Unmarshal(e.Body, &body); err != nil {
				t.Fatal(err)
			}
			found = true
		}
	}
	return body, found
}

func TestMessageWithOnlyAnImageStoresTheImage(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newAgents(t, svc, "Ana")["Ana"]
	pic := testPNG(t)

	turnID, _, err := svc.SubmitUserMessage(ctx, bot.ID, "  ", "n1", Upload{Name: "chart.png", Data: pic})
	if err != nil {
		t.Fatalf("submit image-only message: %v", err)
	}

	body, _ := userEntryBody(t, svc, bot.ID)
	if body.Text != "" || len(body.Media) != 1 || !strings.HasSuffix(body.Media[0], ".png") {
		t.Fatalf("user entry = %+v; want no text and one .png image", body)
	}
	files, err := svc.TurnAttachments(ctx, bot.ID, turnID)
	want := Attachment{Path: filepath.Join(svc.MediaDir(), body.Media[0]), Name: "chart.png", Size: int64(len(pic)), Kind: FileImage}
	if err != nil || len(files) != 1 || files[0] != want {
		t.Fatalf("TurnAttachments = %+v, %v; want [%+v]", files, err, want)
	}
	f, typ, err := svc.OpenMedia(body.Media[0])
	if err != nil || typ != "image/png" {
		t.Fatalf("open stored image: type %q, %v; want image/png", typ, err)
	}
	defer f.Close()
	stored, err := io.ReadAll(f)
	if err != nil || !bytes.Equal(stored, pic) {
		t.Fatalf("stored image = %d bytes, %v; want the %d bytes sent", len(stored), err, len(pic))
	}
}

func TestMessageWithBadFilesIsRejectedAndStoresNothing(t *testing.T) {
	pic := Upload{Name: "a.png", Data: testPNG(t)}
	tooLarge := append(append([]byte{}, pic.Data...), make([]byte, MaxImageBytes)...)
	videoAtLimit := Upload{Data: append(append([]byte{}, testMP4...), make([]byte, MaxVideoBytes-len(testMP4))...)}
	videoTooLarge := append(append([]byte{}, testMP4...), make([]byte, MaxVideoBytes)...)
	pdfTooLarge := append([]byte("%PDF-1.7\n"), make([]byte, MaxPDFBytes-8)...)
	textTooLarge := bytes.Repeat([]byte("a"), MaxTextBytes+1)
	utf16 := []byte("\xff\xfeh\x00i\x00\n\x00")
	officeTooLarge := testOfficeFile(t, "xl/workbook.xml", MaxOfficeBytes+1)
	const notAttachable = " is not a file type Handful can attach: attach an image (PNG, JPEG, GIF, WebP), a video (MP4, WebM, QuickTime), a PDF, a text or code file, or a docx, xlsx or pptx file"
	cases := []struct {
		name    string
		text    string
		files   []Upload
		wantErr string
	}{
		{"five files", "look", []Upload{pic, pic, pic, pic, pic}, "a message can carry at most 4 files"},
		{"image over 10 MB", "look", []Upload{{Data: tooLarge}}, "file 1 is larger than 10 MB"},
		{"video over 50 MB", "look", []Upload{{Name: "clip.mp4", Data: videoTooLarge}}, "clip.mp4 is larger than 50 MB"},
		{"PDF over 25 MB", "look", []Upload{{Name: "big.pdf", Data: pdfTooLarge}}, "big.pdf is larger than 25 MB"},
		{"text over 5 MB", "look", []Upload{{Name: "big.log", Data: textTooLarge}}, "big.log is larger than 5 MB"},
		{"Office file over 25 MB", "look", []Upload{{Name: "big.xlsx", Data: officeTooLarge}}, "big.xlsx is larger than 25 MB"},
		{"files over 100 MB together", "look", []Upload{videoAtLimit, videoAtLimit, pic}, "the files of a message are larger than 100 MB together"},
		{"text file with no names sent", "look", []Upload{{Data: testPNG(t)}, {Data: []byte("hello, world")}}, "file 2" + notAttachable},
		{"exe", "look", []Upload{{Name: "setup.exe", Data: []byte("MZ\x90\x00\x03\x00\x00\x00")}}, "setup.exe" + notAttachable},
		{"zip", "look", []Upload{{Name: "src.zip", Data: []byte("PK\x03\x04\x14\x00\x00\x00")}}, "src.zip" + notAttachable},
		{"ZIP archive", "look", []Upload{{Name: "src.zip", Data: testZip(t, zipEntry{"main.go", 10})}}, "src.zip" + notAttachable},
		{"Word file with macros", "look", []Upload{{Name: "report.docm", Data: testDocx(t, zipEntry{"word/vbaProject.bin", 100})}}, "report.docm contains macros; Handful does not attach Office files with macros"},
		{"Excel file with a macro sheet", "look", []Upload{{Name: "book.xlsx", Data: testZip(t, zipEntry{"[Content_Types].xml", 1}, zipEntry{"xl/workbook.xml", 1}, zipEntry{"xl/macrosheets/sheet1.xml", 1})}}, "book.xlsx contains macros; Handful does not attach Office files with macros"},
		{"Office file that unpacks to 1 GB", "look", []Upload{{Name: "plan.docx", Data: testDocx(t, zipEntry{"word/media/image1.png", 1 << 30})}}, "plan.docx unpacks to more than 500 MB; Handful does not attach it"},
		{"legacy Word", "look", []Upload{{Name: "memo.doc", Data: []byte("\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1")}}, "memo.doc" + notAttachable},
		{"html", "look", []Upload{{Name: "page.html", Data: []byte("<html><script>alert(1)</script></html>")}}, "page.html" + notAttachable},
		{"svg", "look", []Upload{{Name: "logo.svg", Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)}}, "logo.svg" + notAttachable},
		{"xml", "look", []Upload{{Name: "feed.xml", Data: []byte(`<?xml version="1.0"?><feed/>`)}}, "feed.xml" + notAttachable},
		{"no extension", "look", []Upload{{Name: "Makefile", Data: []byte("all:\n\techo hi\n")}}, "Makefile" + notAttachable},
		{"text extension on a non-text type", "look", []Upload{{Name: "notes.pdf", Data: []byte("just text")}}, "notes.pdf" + notAttachable},
		{"UTF-16 log", "look", []Upload{{Name: "app.log", Data: utf16}}, "app.log is not UTF-8 text; save it as UTF-8 and attach it again"},
		{"text with a NUL byte", "look", []Upload{{Name: "dump.txt", Data: []byte("a\x00b")}}, "dump.txt is not UTF-8 text; save it as UTF-8 and attach it again"},
		{"no text and no file", " ", nil, "message text is empty"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			svc := newTestService(t)
			bot := newAgents(t, svc, "Ana")["Ana"]

			_, _, err := svc.SubmitUserMessage(context.Background(), bot.ID, c.text, "n1", c.files...)

			if !errors.Is(err, ErrInvalid) || !strings.HasSuffix(err.Error(), ": "+c.wantErr) {
				t.Fatalf("error = %v; want invalid input ending in %q", err, c.wantErr)
			}
			if body, found := userEntryBody(t, svc, bot.ID); found {
				t.Fatalf("user entry %+v was stored; want none", body)
			}
			files, err := os.ReadDir(svc.MediaDir())
			if err != nil || len(files) != 0 {
				t.Fatalf("media dir has %d files, %v; want none", len(files), err)
			}
		})
	}
}

// Each kind is accepted at its exact limit, and stored as a new UUID plus the
// extension of its type, whatever name the user's device gave it.
func TestFilesAreStoredByTheirTypeWithTheirNamesAndSizes(t *testing.T) {
	pdf := append([]byte("%PDF-1.7\n"), make([]byte, MaxPDFBytes-9)...)
	text := bytes.Repeat([]byte("a"), MaxTextBytes)
	bomCSV := []byte("\xef\xbb\xbfid,total\n1,20\n")
	cases := []struct {
		name     string
		upload   Upload
		wantExt  string
		wantType string
		wantName string
	}{
		{"PDF at 25 MB", Upload{Name: "invoice.pdf", Data: pdf}, ".pdf", "application/pdf", "invoice.pdf"},
		{"text at 5 MB", Upload{Name: "server.log", Data: text}, ".log", "text/plain; charset=utf-8", "server.log"},
		{"UTF-8 CSV with a byte order mark", Upload{Name: "orders.CSV", Data: bomCSV}, ".csv", "text/plain; charset=utf-8", "orders.CSV"},
		{"a PDF named as text is a PDF", Upload{Name: "notes.txt", Data: []byte("%PDF-1.4\n%%EOF\n")}, ".pdf", "application/pdf", "notes.txt"},
		{"docx at 25 MB", Upload{Name: "Q4 plan.docx", Data: testOfficeFile(t, "word/document.xml", MaxOfficeBytes)}, ".docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", "Q4 plan.docx"},
		{"xlsx", Upload{Name: "budget.xlsx", Data: testOfficeFile(t, "xl/workbook.xml", 2000)}, ".xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", "budget.xlsx"},
		{"pptx", Upload{Name: "deck.pptx", Data: testOfficeFile(t, "ppt/presentation.xml", 2000)}, ".pptx", "application/vnd.openxmlformats-officedocument.presentationml.presentation", "deck.pptx"},
		{"a PDF named as an Office file is a PDF", Upload{Name: "x.docx", Data: []byte("%PDF-1.4\n%%EOF\n")}, ".pdf", "application/pdf", "x.docx"},
		{"an Office file named as text is an Office file", Upload{Name: "notes.txt", Data: testOfficeFile(t, "word/document.xml", 2000)}, ".docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", "notes.txt"},
		{"an Office file that states 400 MB unpacked", Upload{Name: "video.pptx", Data: testZip(t, zipEntry{"[Content_Types].xml", 1}, zipEntry{"ppt/presentation.xml", 1}, zipEntry{"ppt/media/media1.mp4", 400 << 20})}, ".pptx", "application/vnd.openxmlformats-officedocument.presentationml.presentation", "video.pptx"},
		{"script as text", Upload{Name: "app.js", Data: []byte("<script>alert(1)</script>")}, ".js", "text/plain; charset=utf-8", "app.js"},
		{"a name that tries to leave the folder", Upload{Name: "../../etc/passwd.txt", Data: []byte("root:x:0:0")}, ".txt", "text/plain; charset=utf-8", "passwd.txt"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			svc := newTestService(t)
			bot := newAgents(t, svc, "Ana")["Ana"]

			if _, _, err := svc.SubmitUserMessage(ctx, bot.ID, "here", "n1", c.upload); err != nil {
				t.Fatalf("submit %s: %v", c.upload.Name, err)
			}

			body, _ := userEntryBody(t, svc, bot.ID)
			if len(body.Media) != 1 || !strings.HasSuffix(body.Media[0], c.wantExt) || uuid.Validate(strings.TrimSuffix(body.Media[0], c.wantExt)) != nil {
				t.Fatalf("media = %v; want one file named by a UUID plus %s", body.Media, c.wantExt)
			}
			if len(body.Names) != 1 || body.Names[0] != c.wantName || len(body.Sizes) != 1 || body.Sizes[0] != len(c.upload.Data) {
				t.Fatalf("names = %q, sizes = %v; want [%q] and [%d]", body.Names, body.Sizes, c.wantName, len(c.upload.Data))
			}
			f, typ, err := svc.OpenMedia(body.Media[0])
			if err != nil || typ != c.wantType {
				t.Fatalf("open stored file: type %q, %v; want %q", typ, err, c.wantType)
			}
			stored, _ := io.ReadAll(f)
			f.Close()
			if !bytes.Equal(stored, c.upload.Data) {
				t.Fatalf("stored %d bytes; want the %d bytes sent", len(stored), len(c.upload.Data))
			}
			if entries, _ := os.ReadDir(svc.MediaDir()); len(entries) != 1 {
				t.Fatalf("media dir has %d files; want 1", len(entries))
			}
		})
	}
}

func TestDisplayNameDropsFoldersAndControlCharactersAndCutsLongNames(t *testing.T) {
	long := strings.Repeat("a", 130)
	cases := []struct{ raw, want string }{
		{"report.pdf", "report.pdf"},
		{"../../etc/passwd.txt", "passwd.txt"},
		{`C:\Users\me\notes.md`, "notes.md"},
		{"a\x00b\nc\u0085.txt", "abc.txt"},
		{long + ".pdf", strings.Repeat("a", 116) + ".pdf"},
		{strings.Repeat("é", 120), strings.Repeat("é", 120)},
		{"x." + long, ("x." + long)[:120]},
		{"x." + strings.Repeat("a", 119), "x." + strings.Repeat("a", 118)},
		{"dir/", ""},
	}
	for _, c := range cases {
		if got := displayName(c.raw); got != c.want {
			t.Errorf("displayName(%q) = %q; want %q", c.raw, got, c.want)
		}
	}
}

// A client that sends no names gets the labels "file 1", "file 2" in errors
// and as the files' names.
func TestFilesWithNoNamesAreNamedByTheirPlace(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newAgents(t, svc, "Ana")["Ana"]
	pic := testPNG(t)

	if _, _, err := svc.SubmitUserMessage(ctx, bot.ID, "look", "n1", Upload{Data: pic}, Upload{Name: "/", Data: testMP4}); err != nil {
		t.Fatal(err)
	}

	body, _ := userEntryBody(t, svc, bot.ID)
	if strings.Join(body.Names, ",") != "file 1,file 2" {
		t.Fatalf("names = %q; want file 1 and file 2", body.Names)
	}
}

// An entry stored before names were kept has only media; a file that is gone
// has no size.
func TestAttachmentsOfAnOlderEntryAreNamedByTheirPlace(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.png"), make([]byte, 10), 0o600); err != nil {
		t.Fatal(err)
	}

	got := Attachments(dir, []string{"a.png", "b.mp4", "c.pdf", "d.csv"}, nil)

	want := []Attachment{
		{Path: filepath.Join(dir, "a.png"), Name: "file 1", Size: 10, Kind: FileImage},
		{Path: filepath.Join(dir, "b.mp4"), Name: "file 2", Size: -1, Kind: FileVideo},
		{Path: filepath.Join(dir, "c.pdf"), Name: "file 3", Size: -1, Kind: FilePDF},
		{Path: filepath.Join(dir, "d.csv"), Name: "file 4", Size: -1, Kind: FileText},
	}
	if len(got) != len(want) {
		t.Fatalf("Attachments = %+v; want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("attachment %d = %+v; want %+v", i+1, got[i], want[i])
		}
	}
}

func TestOpenMediaFindsNothingOutsideTheStoredMedia(t *testing.T) {
	svc := newTestService(t)
	for _, name := range []string{"../yargpt.db", "yargpt.db", uuid.NewString() + ".txt", uuid.NewString() + ".png", ""} {
		if f, _, err := svc.OpenMedia(name); !errors.Is(err, ErrNotFound) {
			if f != nil {
				f.Close()
			}
			t.Errorf("OpenMedia(%q) error = %v; want not found", name, err)
		}
	}
}

// Files that users attached before videos were accepted are in "images".
func TestStartupMovesTheImagesDirToMedia(t *testing.T) {
	dir := t.TempDir()
	name := uuid.NewString() + ".png"
	if err := os.MkdirAll(filepath.Join(dir, "images"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "images", name), testPNG(t), 0o600); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Open(context.Background(), filepath.Join(dir, "yargpt.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })

	svc, err := New(conn, dir, time.UTC)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	f, _, err := svc.OpenMedia(name)
	if err != nil {
		t.Fatalf("open the moved file: %v", err)
	}
	f.Close()
	if _, err := os.Stat(filepath.Join(dir, "images")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("images dir after startup: %v; want it gone", err)
	}
}

func TestVideosAreStoredAndOpenedWithTheirType(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newAgents(t, svc, "Ana")["Ana"]

	if _, _, err := svc.SubmitUserMessage(ctx, bot.ID, "clips", "n1", Upload{Data: testMP4}, Upload{Data: testWebM}, Upload{Data: testMOV}); err != nil {
		t.Fatalf("submit videos: %v", err)
	}

	body, _ := userEntryBody(t, svc, bot.ID)
	want := []struct{ ext, typ string }{{".mp4", "video/mp4"}, {".webm", "video/webm"}, {".mov", "video/quicktime"}}
	if len(body.Media) != len(want) {
		t.Fatalf("media = %v; want %d files", body.Media, len(want))
	}
	for i, w := range want {
		f, typ, err := svc.OpenMedia(body.Media[i])
		if err != nil || !strings.HasSuffix(body.Media[i], w.ext) || typ != w.typ {
			t.Errorf("file %d = %s, type %q, %v; want %s and %s", i+1, body.Media[i], typ, err, w.ext, w.typ)
			continue
		}
		f.Close()
	}
}

func TestBotFilesAreCopiedIntoTheMediaStore(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bots := newAgents(t, svc, "Ana", "Bo")
	ana := bots["Ana"]
	pic := testPNG(t)
	if err := os.WriteFile(filepath.Join(svc.Workspace(ana.ID), "chart.png"), pic, 0o600); err != nil {
		t.Fatal(err)
	}
	clip := filepath.Join(t.TempDir(), "demo.mov")
	if err := os.WriteFile(clip, testMOV, 0o600); err != nil {
		t.Fatal(err)
	}

	report := []byte("# Report\n")
	if err := os.WriteFile(filepath.Join(svc.Workspace(ana.ID), "report.md"), report, 0o600); err != nil {
		t.Fatal(err)
	}
	pdf := []byte("%PDF-1.7\n%%EOF\n")
	if err := os.WriteFile(filepath.Join(svc.Workspace(ana.ID), "invoice.pdf"), pdf, 0o600); err != nil {
		t.Fatal(err)
	}

	e, err := svc.AppendBotMessage(ctx, ana.ID, "t1", "", []string{"chart.png", clip, "report.md", "./invoice.pdf"}, false, false)
	if err != nil {
		t.Fatalf("bot message with files: %v", err)
	}
	var body struct {
		Media []string
		Names []string
		Sizes []int
	}
	if err := json.Unmarshal(e.Body, &body); err != nil || len(body.Media) != 4 {
		t.Fatalf("bot entry = %s, %v; want four files", e.Body, err)
	}
	if got := strings.Join(body.Names, ","); got != "chart.png,demo.mov,report.md,invoice.pdf" {
		t.Fatalf("names = %s; want the base names of the paths", got)
	}
	if got := fmt.Sprint(body.Sizes); got != fmt.Sprint([]int{len(pic), len(testMOV), len(report), len(pdf)}) {
		t.Fatalf("sizes = %s; want each file's size", got)
	}
	for i, content := range [][]byte{pic, testMOV, report, pdf} {
		f, _, err := svc.OpenMedia(body.Media[i])
		if err != nil {
			t.Fatalf("open file %d: %v", i+1, err)
		}
		stored, _ := io.ReadAll(f)
		f.Close()
		if !bytes.Equal(stored, content) {
			t.Errorf("stored file %d has %d bytes; want the %d bytes of the bot's file", i+1, len(stored), len(content))
		}
	}

	sheet := testOfficeFile(t, "xl/workbook.xml", 2000)
	if err := os.WriteFile(filepath.Join(svc.Workspace(ana.ID), "budget.xlsx"), sheet, 0o600); err != nil {
		t.Fatal(err)
	}
	room, err := svc.CreateRoom(ctx, "Plan", "", []string{ana.ID, bots["Bo"].ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PostToRoom(ctx, room.ID, ana.ID, "t2", "the chart", []string{"chart.png", "report.md", "budget.xlsx"}, 0, false); err != nil {
		t.Fatalf("room post with files: %v", err)
	}
	entries, err := svc.Entries(ctx, room.ID, 0, 0)
	if err != nil || len(entries) == 0 {
		t.Fatalf("room entries = %v, %v; want the post", entries, err)
	}
	if err := json.Unmarshal(entries[len(entries)-1].Body, &body); err != nil || len(body.Media) != 3 || !strings.HasSuffix(body.Media[2], ".xlsx") || strings.Join(body.Names, ",") != "chart.png,report.md,budget.xlsx" {
		t.Fatalf("room post = %s, %v; want three files named chart.png, report.md and budget.xlsx, the last stored as .xlsx", entries[len(entries)-1].Body, err)
	}
}

func TestBadBotFilesAreRejectedAndStoreNothing(t *testing.T) {
	cases := []struct {
		name    string
		file    func(t *testing.T, workspace string) string
		wantErr string
	}{
		{"missing file", func(t *testing.T, _ string) string { return "nope.png" }, "nope.png does not exist"},
		{"directory", func(t *testing.T, ws string) string { return ws }, "is not a regular file"},
		{"html file", func(t *testing.T, ws string) string {
			if err := os.WriteFile(filepath.Join(ws, "page.html"), []byte("<html></html>"), 0o600); err != nil {
				t.Fatal(err)
			}
			return "page.html"
		}, "page.html is not a file type Handful can attach: attach an image (PNG, JPEG, GIF, WebP), a video (MP4, WebM, QuickTime), a PDF, a text or code file, or a docx, xlsx or pptx file"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			svc := newTestService(t)
			bot := newAgents(t, svc, "Ana")["Ana"]
			path := c.file(t, svc.Workspace(bot.ID))

			_, err := svc.AppendBotMessage(context.Background(), bot.ID, "t1", "see", []string{path}, false, false)

			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("error = %v; want invalid input with %q", err, c.wantErr)
			}
			entries, _ := svc.Entries(context.Background(), bot.ID, 0, 0)
			files, _ := os.ReadDir(svc.MediaDir())
			if len(entries) != 0 || len(files) != 0 {
				t.Fatalf("stored %d entries and %d files; want none", len(entries), len(files))
			}
		})
	}
}

func TestBotFilesComeOnlyFromTheWorkspaceTheMediaFolderAndTemp(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	tmp := t.TempDir()
	svc.tempDirs = []string{tmp}
	ana := newAgents(t, svc, "Ana")["Ana"]
	pic := testPNG(t)
	write := func(path string) string {
		t.Helper()
		if err := os.WriteFile(path, pic, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	write(filepath.Join(svc.Workspace(ana.ID), "in-workspace.png"))
	inTemp := write(filepath.Join(tmp, "in-temp.png"))
	outside := write(filepath.Join(t.TempDir(), "photo.png"))
	if err := os.Symlink(outside, filepath.Join(svc.Workspace(ana.ID), "link.png")); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{"in-workspace.png", inTemp} {
		if _, err := svc.AppendBotMessage(ctx, ana.ID, "t1", "", []string{path}, false, false); err != nil {
			t.Errorf("file %s: %v; want it accepted", path, err)
		}
	}
	escape, err := filepath.Rel(svc.Workspace(ana.ID), outside)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{outside, "link.png", escape} {
		_, err := svc.AppendBotMessage(ctx, ana.ID, "t1", "", []string{path}, false, false)
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("file %s outside the allowed folders: err = %v; want ErrInvalid", path, err)
		}
	}
}
