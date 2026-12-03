package core

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

// zipEntry is an entry of a test ZIP file: its name and the uncompressed size
// that the central directory states for it.
type zipEntry struct {
	name string
	size uint64
}

// testZip builds a ZIP file whose entries state the given uncompressed sizes
// but hold one stored byte each, so a stated size of 1 GB costs no memory and
// any read of an entry's content fails.
func testZip(t *testing.T, entries ...zipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, e := range entries {
		ew, err := w.CreateRaw(&zip.FileHeader{
			Name:               e.name,
			Method:             zip.Store,
			CompressedSize64:   1,
			UncompressedSize64: e.size,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ew.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func testDocx(t *testing.T, extra ...zipEntry) []byte {
	t.Helper()
	return testZip(t, append([]zipEntry{{"[Content_Types].xml", 1000}, {"word/document.xml", 5000}}, extra...)...)
}

// testOfficeFile builds an Office file of exactly size bytes: its content
// types, its main part and a stored padding entry that fills it up.
func testOfficeFile(t *testing.T, mainPart string, size int) []byte {
	t.Helper()
	build := func(padding int) []byte {
		var buf bytes.Buffer
		w := zip.NewWriter(&buf)
		for _, name := range []string{"[Content_Types].xml", mainPart} {
			if _, err := w.Create(name); err != nil {
				t.Fatal(err)
			}
		}
		pw, err := w.CreateHeader(&zip.FileHeader{Name: "docProps/padding.bin", Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pw.Write(make([]byte, padding)); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	data := build(size - len(build(0)))
	if len(data) != size {
		t.Fatalf("test Office file has %d bytes; want %d", len(data), size)
	}
	return data
}

const (
	testE1 = " is not a file type Handful can attach: attach an image (PNG, JPEG, GIF, WebP), a video (MP4, WebM, QuickTime), a PDF, a text or code file, or a docx, xlsx or pptx file"
	testE3 = " contains macros; Handful does not attach Office files with macros"
	testE4 = " unpacks to more than 500 MB; Handful does not attach it"
)

func wantInvalid(t *testing.T, err error, want string) {
	t.Helper()
	if !errors.Is(err, ErrInvalid) || !strings.HasSuffix(err.Error(), ": "+want) {
		t.Fatalf("error = %v; want invalid input ending in %q", err, want)
	}
}

func TestOfficeFilesAreStoredWithTheExtensionOfTheirEntryNames(t *testing.T) {
	cases := []struct {
		name    string
		entries []zipEntry
		want    string
	}{
		{"docx", []zipEntry{{"[Content_Types].xml", 1}, {"_rels/.rels", 1}, {"word/document.xml", 1}}, ".docx"},
		{"xlsx", []zipEntry{{"[Content_Types].xml", 1}, {"xl/workbook.xml", 1}, {"xl/worksheets/sheet1.xml", 1}}, ".xlsx"},
		{"pptx", []zipEntry{{"[Content_Types].xml", 1}, {"ppt/presentation.xml", 1}, {"ppt/slides/slide1.xml", 1}}, ".pptx"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ext, err := officeExt("notes.txt", testZip(t, c.entries...))
			if err != nil || ext != c.want {
				t.Fatalf("officeExt = %q, %v; want %q", ext, err, c.want)
			}
		})
	}
}

func TestFilesThatAreNotZipFilesAreNotOfficeFiles(t *testing.T) {
	for name, data := range map[string][]byte{
		"PDF":   []byte("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n"),
		"text":  []byte("PK is a text file that starts like a ZIP name"),
		"empty": nil,
	} {
		t.Run(name, func(t *testing.T) {
			ext, err := officeExt("x.docx", data)
			if err != nil || ext != "" {
				t.Fatalf("officeExt = %q, %v; want no Office file and no error", ext, err)
			}
		})
	}
}

func TestZipFilesThatAreNotOfficeFilesAreRefused(t *testing.T) {
	cases := map[string][]byte{
		"plain ZIP":                      testZip(t, zipEntry{"notes.txt", 10}),
		"content types only":             testZip(t, zipEntry{"[Content_Types].xml", 10}),
		"document without content types": testZip(t, zipEntry{"word/document.xml", 10}),
		"document in a folder":           testZip(t, zipEntry{"[Content_Types].xml", 10}, zipEntry{"x/word/document.xml", 10}),
		"unreadable central directory":   append([]byte("PK\x03\x04"), make([]byte, 100)...),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			ext, err := officeExt("archive.docx", data)
			if ext != "" {
				t.Fatalf("extension = %q; want none", ext)
			}
			wantInvalid(t, err, "archive.docx"+testE1)
		})
	}
}

func TestOfficeFilesWithMacrosAreRefused(t *testing.T) {
	cases := []struct {
		label string
		data  []byte
	}{
		{"report.docm", testDocx(t, zipEntry{"word/vbaProject.bin", 100})},
		{"report.docx", testDocx(t, zipEntry{"word/vbaProject.bin", 100})},
		{"deck.pptx", testZip(t, zipEntry{"[Content_Types].xml", 1}, zipEntry{"ppt/presentation.xml", 1}, zipEntry{"ppt/vbaProject.bin", 1})},
		{"book.xlsx", testZip(t, zipEntry{"[Content_Types].xml", 1}, zipEntry{"xl/workbook.xml", 1}, zipEntry{"xl/macrosheets/sheet1.xml", 1})},
	}
	for _, c := range cases {
		t.Run(c.label, func(t *testing.T) {
			ext, err := officeExt(c.label, c.data)
			if ext != "" {
				t.Fatalf("extension = %q; want none", ext)
			}
			wantInvalid(t, err, c.label+testE3)
		})
	}
}

func TestOfficeFilesThatStateMoreThan500MBUnpackedAreRefused(t *testing.T) {
	cases := []struct {
		name    string
		data    []byte
		wantErr string
	}{
		{"1 GB", testDocx(t, zipEntry{"word/media/image1.png", 1 << 30}), testE4},
		{"500 MB and 1 byte", testZip(t, zipEntry{"[Content_Types].xml", 250 << 20}, zipEntry{"word/document.xml", 250<<20 + 1}), testE4},
		{"sizes that wrap around 64 bits", testDocx(t, zipEntry{"word/a.bin", 1 << 63}, zipEntry{"word/b.bin", 1 << 63}), testE4},
		{"500 MB", testZip(t, zipEntry{"[Content_Types].xml", 250 << 20}, zipEntry{"word/document.xml", 250 << 20}), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ext, err := officeExt("plan.docx", c.data)

			if c.wantErr != "" {
				wantInvalid(t, err, "plan.docx"+c.wantErr)
				return
			}
			if err != nil || ext != ".docx" {
				t.Fatalf("officeExt = %q, %v; want .docx", ext, err)
			}
		})
	}
}

// The check must not read entry content: the test entries hold one byte but
// state far more, so any read of them fails.
func TestOfficeCheckReadsNoEntryContent(t *testing.T) {
	data := testDocx(t, zipEntry{"word/media/video1.mp4", 400 << 20})
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range r.File {
		rc, err := f.Open()
		if err == nil {
			_, err = io.Copy(io.Discard, rc)
		}
		if err == nil {
			t.Fatalf("entry %s reads without error; the test needs entries that cannot be read", f.Name)
		}
	}

	if ext, err := officeExt("plan.docx", data); err != nil || ext != ".docx" {
		t.Fatalf("officeExt = %q, %v; want .docx without reading an entry", ext, err)
	}
}
