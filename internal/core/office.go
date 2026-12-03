package core

import (
	"archive/zip"
	"bytes"
	"strings"
)

// MaxOfficeUnpackedBytes bounds the uncompressed size that the ZIP central
// directory of an Office file states for all its entries together, so that a
// bot that unpacks the file with a skill or a tool does not unpack a ZIP bomb.
const MaxOfficeUnpackedBytes = 500 << 20

// officeMainParts maps the main part of each accepted Office file to the
// extension of its stored file.
var officeMainParts = []struct{ name, ext string }{
	{"word/document.xml", ".docx"},
	{"xl/workbook.xml", ".xlsx"},
	{"ppt/presentation.xml", ".pptx"},
}

// notAttachable is the error for a file that matches no accepted kind.
func notAttachable(label string) error {
	return invalid("%s is not a file type Handful can attach: attach an image (PNG, JPEG, GIF, WebP), a video (MP4, WebM, QuickTime), a PDF, a text or code file, or a docx, xlsx or pptx file", label)
}

// officeExt returns the extension to store an Office file under: ".docx",
// ".xlsx" or ".pptx". It returns "" and no error when data is not a ZIP file.
// It reads only the ZIP central directory, which states the entry names and
// sizes; it never opens an entry, so a ZIP bomb costs nothing here.
func officeExt(label string, data []byte) (string, error) {
	if !bytes.HasPrefix(data, []byte("PK\x03\x04")) {
		return "", nil
	}
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", notAttachable(label)
	}
	ext := officeKind(r.File)
	if ext == "" {
		return "", notAttachable(label)
	}
	var unpacked uint64
	for _, f := range r.File {
		if strings.HasSuffix(f.Name, "vbaProject.bin") || strings.HasPrefix(f.Name, "xl/macrosheets/") {
			return "", invalid("%s contains macros; Handful does not attach Office files with macros", label)
		}
		if f.UncompressedSize64 > MaxOfficeUnpackedBytes-unpacked {
			return "", invalid("%s unpacks to more than %d MB; Handful does not attach it", label, MaxOfficeUnpackedBytes>>20)
		}
		unpacked += f.UncompressedSize64
	}
	return ext, nil
}

// officeKind returns the stored extension for the entries of an Office file,
// or "" when they are not those of a docx, xlsx or pptx file.
func officeKind(files []*zip.File) string {
	names := make(map[string]bool, len(files))
	for _, f := range files {
		names[f.Name] = true
	}
	if !names["[Content_Types].xml"] {
		return ""
	}
	for _, part := range officeMainParts {
		if names[part.name] {
			return part.ext
		}
	}
	return ""
}
