// Copyright 2015 Daniel Theophanes.
// Use of this source code is governed by a zlib-style
// license that can be found in the LICENSE file.

package service

import (
	"bytes"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/template"
)

const version = "openbsd"
const configDir = "/etc/rc.d"

type openbsdSystem struct{}

func (openbsdSystem) String() string {
	return version
}
func (openbsdSystem) Detect() bool {
	return true
}
func (openbsdSystem) Interactive() bool {
	return interactive
}
func (openbsdSystem) New(i Interface, c *Config) (Service, error) {
	s := &openbsdService{
		i:      i,
		Config: c,
	}

	return s, nil
}

func init() {
	ChooseSystem(openbsdSystem{})
}

var interactive = false

func init() {
	var err error
	interactive, err = isInteractive()
	if err != nil {
		panic(err)
	}
}

func isInteractive() (bool, error) {
	return os.Getenv("IS_DAEMON") != "1", nil
}

type openbsdService struct {
	i Interface
	*Config
}

func (s *openbsdService) String() string {
	if len(s.DisplayName) > 0 {
		return s.DisplayName
	}
	return s.Name
}

func (s *openbsdService) Platform() string {
	return version
}

func (s *openbsdService) template() *template.Template {
	customConfig := s.Option.string(optionSysvScript, "")

	if customConfig != "" {
		return template.Must(template.New("").Parse(customConfig))
	}
	return template.Must(template.New("").Parse(rcdScript))
}

func (s *openbsdService) configPath() (string, error) {
	if _, err := os.Stat(configDir); err != nil {
		return "", err
	}
	return filepath.Join(configDir, s.Config.Name), nil
}

func (s *openbsdService) Install() error {
	path, err := s.execPath()
	if err != nil {
		return err
	}

	// write start script
	confPath, err := s.configPath()
	if err != nil {
		return err
	}
	if _, err = os.Stat(confPath); err == nil {
		return fmt.Errorf("Init already exists: %s", confPath)
	}

	// Silently dropping an isolation setting would run the daemon outside the
	// root the caller asked for.
	if s.Config.ChRoot != "" {
		return fmt.Errorf("ChRoot is not supported on openbsd")
	}
	if strings.ContainsAny(s.Config.WorkingDirectory, "\"`$\\\n") {
		return fmt.Errorf("WorkingDirectory contains characters unsafe for an rc.d script: %q", s.Config.WorkingDirectory)
	}

	var to = &struct {
		*Config
		Path string
	}{
		s.Config,
		path,
	}

	// Render before touching the destination, so a bad custom template cannot
	// leave a partial script behind that blocks the next install.
	var buf bytes.Buffer
	if err = s.template().Execute(&buf, to); err != nil {
		return err
	}

	if err = writeInstallScript(confPath, buf.Bytes()); err != nil {
		return err
	}

	// rcctl(8) refuses to start a daemon that is not enabled.
	if err = run("rcctl", "enable", s.Name); err != nil {
		os.Remove(confPath)
		return err
	}
	return nil
}

// writeInstallScript writes the rendered script with the 0555 mode rc.d
// scripts use on OpenBSD, removing the file again when any step fails.
func writeInstallScript(path string, data []byte) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	if err = f.Close(); err != nil {
		os.Remove(path)
		return err
	}
	if err = os.Chmod(path, 0555); err != nil {
		os.Remove(path)
		return err
	}
	return nil
}

func (s *openbsdService) Uninstall() error {
	if err := run("rcctl", "disable", s.Name); err != nil {
		return err
	}

	cp, err := s.configPath()
	if err != nil {
		return err
	}
	return os.Remove(cp)
}

func (s *openbsdService) Status() (Status, error) {
	cp, err := s.configPath()
	if err != nil {
		return StatusUnknown, err
	}

	if _, err = os.Stat(cp); os.IsNotExist(err) {
		return StatusStopped, ErrNotInstalled
	}

	status, _, err := runCommand("rcctl", false, "check", s.Name)
	if status == 1 {
		return StatusStopped, nil
	} else if err != nil {
		return StatusUnknown, err
	}
	return StatusRunning, nil
}

func (s *openbsdService) Start() error {
	return run("rcctl", "start", s.Name)
}

func (s *openbsdService) Stop() error {
	return run("rcctl", "stop", s.Name)
}

func (s *openbsdService) Restart() error {
	return run("rcctl", "restart", s.Name)
}

func (s *openbsdService) Run() error {
	var err error

	err = s.i.Start(s)
	if err != nil {
		return err
	}

	s.Option.funcSingle(optionRunWait, func() {
		var sigChan = make(chan os.Signal, 3)
		signal.Notify(sigChan, syscall.SIGTERM, os.Interrupt)
		<-sigChan
	})()

	return s.i.Stop(s)
}

func (s *openbsdService) Logger(errs chan<- error) (Logger, error) {
	if interactive {
		return ConsoleLogger, nil
	}
	return s.SystemLogger(errs)
}

func (s *openbsdService) SystemLogger(errs chan<- error) (Logger, error) {
	return newSysLogger(s.Name, errs)
}

// The whole command lives in daemon rather than daemon_flags, so an operator
// flag override (rcctl set <name> flags ...) cannot strip required arguments.
// daemon_logger sends the daemon's output to syslog.
var rcdScript = `#!/bin/ksh
#
# rc.d script for {{.Name}}, generated by the service installer.

daemon="{{.Path}}{{range .Arguments}} {{.}}{{end}}"
{{if .WorkingDirectory}}daemon_execdir="{{.WorkingDirectory}}"
{{end}}daemon_logger="daemon.info"

. /etc/rc.d/rc.subr

export IS_DAEMON=1
rc_bg=YES
rc_reload=NO

rc_cmd $1
`
