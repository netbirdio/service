package service

import (
	"io/ioutil"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenBSDWriteInstallScriptExclusive(t *testing.T) {
	dir, err := ioutil.TempDir("", "rc.d")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)

	path := filepath.Join(dir, "example")
	if err := writeInstallScript(path, []byte("original")); err != nil {
		t.Fatal(err)
	}
	if err := writeInstallScript(path, []byte("replacement")); !os.IsExist(err) {
		t.Fatalf("second write returned %v, want file exists", err)
	}
	got, err := ioutil.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "original" {
		t.Errorf("existing script changed to %q", got)
	}
}

func TestOpenBSDWorkingDirectory(t *testing.T) {
	s := &openbsdService{Config: &Config{WorkingDirectory: "/tmp/service dir;echo oops"}}
	script, err := s.renderInstallScript("/bin/example")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(script), `daemon_execdir="'/tmp/service dir;echo oops'"`) {
		t.Errorf("working directory missing or incorrectly quoted in script:\n%s", script)
	}

	for _, char := range "\"'`$\\\n" {
		s.WorkingDirectory = "/tmp/a" + string(char) + "b"
		if _, err := s.renderInstallScript("/bin/example"); err == nil {
			t.Errorf("accepted unsafe working directory %q", s.WorkingDirectory)
		}
	}
}

func TestOpenBSDCustomScript(t *testing.T) {
	s := &openbsdService{Config: &Config{ChRoot: "/jail"}}
	if _, err := s.renderInstallScript("/bin/example"); err == nil {
		t.Fatal("built-in script silently ignored ChRoot")
	}

	s.WorkingDirectory = "/tmp/a$b"
	s.Option = KeyValue{optionSysvScript: `chroot '{{.ChRoot}}' {{.Path}} '{{.WorkingDirectory}}'`}
	script, err := s.renderInstallScript("/bin/example")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(script), "chroot '/jail' /bin/example '/tmp/a$b'"; got != want {
		t.Errorf("custom script = %q, want %q", got, want)
	}
}
