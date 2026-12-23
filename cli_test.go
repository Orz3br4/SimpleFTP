package main

import (
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestParseArgs(t *testing.T) {
	for _, c := range []struct {
		in, want []string
		pin      string
	}{
		{[]string{"a.txt", "-pin", "12", "b.txt"}, []string{"a.txt", "b.txt"}, "12"},
		{[]string{"-pin=12", "a.txt"}, []string{"a.txt"}, "12"},
		{[]string{"-pin", "12", "--", "-odd", "-pin"}, []string{"-odd", "-pin"}, "12"},
		{[]string{"a", "--", "-b"}, []string{"a", "-b"}, ""},
		{nil, nil, ""},
	} {
		fs := flag.NewFlagSet("x", flag.ContinueOnError)
		pin := fs.String("pin", "", "")
		got, err := parseArgs(fs, c.in)
		if err != nil || !slices.Equal(got, c.want) || *pin != c.pin {
			t.Errorf("%q: got %q pin %q err %v", c.in, got, *pin, err)
		}
	}
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if _, err := parseArgs(fs, []string{"-nope"}); !errors.Is(err, errUsage) {
		t.Errorf("err %v", err)
	}
}

func TestHostURL(t *testing.T) {
	for in, want := range map[string]string{
		"192.168.1.10":                     "http://192.168.1.10:8000",
		"192.168.1.10:9000":                "http://192.168.1.10:9000",
		"http://10.0.0.2:8000/#pin=123456": "http://10.0.0.2:8000",
		"https://10.0.0.2":                 "https://10.0.0.2:8000",
		"pc.local":                         "http://pc.local:8000",
		"mypc:9000":                        "http://mypc:9000",
		"localhost":                        "http://localhost:8000",
		"::1":                              "http://[::1]:8000",
		"MYPC":                             "",
		"MYPC (9000)":                      "",
	} {
		if got, ok := hostURL(in); got != want || ok != (want != "") {
			t.Errorf("%q -> %q %v, want %q", in, got, ok, want)
		}
	}
}

func TestExpandFiles(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"a.txt", "b.txt", "c.jpg", "[x].txt"} {
		os.WriteFile(filepath.Join(dir, n), nil, 0o644)
	}
	if got, err := expandFiles([]string{filepath.Join(dir, "?.txt")}); err != nil || len(got) != 2 {
		t.Errorf("got %q, %v", got, err)
	}
	// An existing name is taken literally, whatever characters it has.
	if got, err := expandFiles([]string{filepath.Join(dir, "[x].txt")}); err != nil || len(got) != 1 {
		t.Errorf("got %q, %v", got, err)
	}
	for _, bad := range []string{dir, filepath.Join(dir, "no.txt"), filepath.Join(dir, "*.zip")} {
		if _, err := expandFiles([]string{bad}); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestPrintable(t *testing.T) {
	if got := printable("a\x1b[2J照片\u202e😀"); got != "a?[2J照片?😀" {
		t.Errorf("got %q", got)
	}
}
