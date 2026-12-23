package storage

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCleanRel(t *testing.T) {
	ok := map[string]string{
		"":          ".",
		"/":         ".",
		"photos":    "photos",
		"/photos/":  "photos",
		`a\b`:       "a/b",
		"相片/2026":   "相片/2026",
		"a b/c (1)": "a b/c (1)",
	}
	for in, want := range ok {
		got, err := CleanRel(in)
		if err != nil || got != want {
			t.Errorf("CleanRel(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	bad := []string{"..", "../x", "a/../../x", "a//b", ".simpleftp-tmp", "a/.hidden", "C:/Windows", "C:", "a\x00b", `..\..\x`}
	for _, in := range bad {
		if _, err := CleanRel(in); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("CleanRel(%q) err = %v; want ErrInvalidPath", in, err)
		}
	}
}

func TestSanitizeName(t *testing.T) {
	cases := map[string]string{
		"report.pdf":         "report.pdf",
		"測試 檔案.txt":          "測試 檔案.txt",
		"../../etc/passwd":   "passwd",
		`C:\Users\x\a.txt`:   "a.txt",
		`a<b>c:d"e|f?g*.txt`: "a_b_c_d_e_f_g_.txt",
		"name.  ":            "name",
		".bashrc":            "bashrc",
		"..":                 "file",
		"":                   "file",
		"CON":                "_CON",
		"nul.txt":            "_nul.txt",
		"tab\tand\nnewline":  "tabandnewline",
		"emoji 😀.png":        "emoji 😀.png",
	}
	for in, want := range cases {
		if got := SanitizeName(in); got != want {
			t.Errorf("SanitizeName(%q) = %q; want %q", in, got, want)
		}
	}

	long := strings.Repeat("長", 150) + ".jpg" // 450 bytes of stem
	got := SanitizeName(long)
	if len(got) > maxNameBytes || !strings.HasSuffix(got, ".jpg") || !strings.HasPrefix(got, "長") {
		t.Errorf("long name not truncated correctly: %d bytes %q", len(got), got)
	}
}

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestSaveUniqueNamesAndList(t *testing.T) {
	s := newStore(t)
	for i, want := range []string{"a.txt", "a (1).txt", "a (2).txt"} {
		name, n, err := s.Save(".", "a.txt", strings.NewReader("hello"))
		if err != nil {
			t.Fatal(err)
		}
		if name != want || n != 5 {
			t.Errorf("save #%d = %q, %d; want %q, 5", i, name, n, want)
		}
	}
	// Where the file system ignores case (Windows, macOS), A.TXT is the same file
	// as a.txt and must be renamed; elsewhere it is a different file.
	want := "A.TXT"
	if _, err := os.Stat(filepath.Join(s.Dir(), "A.TXT")); err == nil {
		want = "A (3).TXT"
	}
	if name, _, err := s.Save(".", "A.TXT", strings.NewReader("x")); err != nil || name != want {
		t.Errorf("save A.TXT = %q, %v; want %q", name, err, want)
	}
	if data, err := os.ReadFile(filepath.Join(s.Dir(), "a.txt")); err != nil || string(data) != "hello" {
		t.Errorf("a.txt was changed: %q, %v", data, err)
	}

	if err := os.Mkdir(filepath.Join(s.Dir(), "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	entries, err := s.List(".")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 5 || !entries[0].IsDir || entries[0].Name != "sub" {
		t.Errorf("unexpected listing: %+v", entries)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name, ".") {
			t.Errorf("hidden entry listed: %q", e.Name)
		}
	}
}

func TestSaveFailureLeavesNothing(t *testing.T) {
	s := newStore(t)
	_, _, err := s.Save(".", "broken.bin", errReader{})
	if err == nil {
		t.Fatal("expected error")
	}
	entries, _ := s.List(".")
	if len(entries) != 0 {
		t.Errorf("partial file left behind: %+v", entries)
	}
	tmp, _ := os.ReadDir(filepath.Join(s.Dir(), tmpDirName))
	if len(tmp) != 0 {
		t.Errorf("temp file left behind: %d", len(tmp))
	}
}

func TestOpenTwiceKeepsRecentParts(t *testing.T) {
	dir := t.TempDir()
	s1, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s1.Close()
	tmp := filepath.Join(dir, tmpDirName)
	recent := filepath.Join(tmp, "recent.part")
	old := filepath.Join(tmp, "old.part")
	os.WriteFile(recent, []byte("x"), 0o644)
	os.WriteFile(old, []byte("x"), 0o644)
	past := time.Now().Add(-2 * staleAfter)
	os.Chtimes(old, past, past)

	// A second instance on the same folder must start and must not delete
	// the first one's in-flight upload.
	s2, err := Open(dir)
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	defer s2.Close()
	if _, err := os.Stat(recent); err != nil {
		t.Errorf("recent part removed: %v", err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("stale part kept: %v", err)
	}
}

func TestSaveIntoMissingDir(t *testing.T) {
	s := newStore(t)
	if _, _, err := s.Save("nope", "a.txt", strings.NewReader("x")); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v; want ErrNotFound", err)
	}
}

func TestOpen(t *testing.T) {
	s := newStore(t)
	s.Save(".", "f.txt", strings.NewReader("data"))
	f, info, err := s.Open("f.txt")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if info.Size() != 4 {
		t.Errorf("size = %d", info.Size())
	}
	if _, _, err := s.Open("."); !errors.Is(err, ErrIsDir) {
		t.Errorf("Open(.) err = %v", err)
	}
	if _, _, err := s.Open("missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Open(missing) err = %v", err)
	}
}

func TestSymlinkEscapeBlocked(t *testing.T) {
	s := newStore(t)
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o644)
	if err := os.Symlink(outside, filepath.Join(s.Dir(), "link")); err != nil {
		t.Skipf("cannot create symlink here: %v", err)
	}
	if f, _, err := s.Open("link/secret.txt"); err == nil {
		f.Close()
		t.Fatal("read through a symlink escaping the shared directory")
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("boom") }
