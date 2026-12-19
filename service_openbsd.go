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
	"regexp"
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

	// Render before touching the destination, so a bad custom template cannot
	// leave a partial script behind that blocks the next install.
	script, err := s.renderInstallScript(path)
	if err != nil {
		return err
	}
	if err = writeInstallScript(confPath, script); err != nil {
		return err
	}

	// rcctl(8) refuses to start a daemon that is not enabled.
	if err = run("rcctl", "enable", s.Name); err != nil {
		os.Remove(confPath)
		return err
	}
	return nil
}

var rcdPlainValueRE = regexp.MustCompile(`^[A-Za-z0-9._/:=,@+-]+$`)

// reservedEnvKey reports whether the name belongs to rc.subr's own variables.
func reservedEnvKey(k string) bool {
	switch k {
	case "name", "pexp", "IS_DAEMON":
		return true
	}
	return strings.HasPrefix(k, "daemon") || strings.HasPrefix(k, "rc_") || strings.HasPrefix(k, "_")
}

var envKeyRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (s *openbsdService) renderInstallScript(path string) ([]byte, error) {
	script := s.Option.string(optionSysvScript, "")
	if script == "" {
		// The built-in script cannot run the daemon in a chroot.
		if s.ChRoot != "" {
			return nil, fmt.Errorf("ChRoot is not supported on openbsd")
		}
		// rc.subr inserts daemon_execdir into a second shell command. Protect
		// both the double-quoted assignment and the single-quoted cd argument.
		if strings.ContainsAny(s.WorkingDirectory, "\"'`$\\\n") {
			return nil, fmt.Errorf("WorkingDirectory contains characters unsafe for an rc.d script: %q", s.WorkingDirectory)
		}
		// The daemon string is shell source twice over: rc.subr evals it for
		// pexp and hands it to a second shell to start, and rcctl matches it
		// against the process list. Only characters that survive all three
		// verbatim are allowed, so operators, globs and spaces are refused
		// rather than quoted.
		if !rcdPlainValueRE.MatchString(path) {
			return nil, fmt.Errorf("path contains characters unsafe for an rc.d script: %q", path)
		}
		for _, arg := range s.Arguments {
			if !rcdPlainValueRE.MatchString(arg) {
				return nil, fmt.Errorf("argument contains characters unsafe for an rc.d script: %q", arg)
			}
		}
		for k, v := range s.EnvVars {
			if !envKeyRE.MatchString(k) {
				return nil, fmt.Errorf("environment variable name is not valid in an rc.d script: %q", k)
			}
			// The exports land in the rc.d script's own shell, so a key from
			// rc.subr's control namespace would reconfigure the service
			// manager itself.
			if reservedEnvKey(k) {
				return nil, fmt.Errorf("environment variable name collides with the rc.d script's own namespace: %q", k)
			}
			if strings.ContainsAny(v, "\"'`$\\\n") {
				return nil, fmt.Errorf("environment variable %s contains characters unsafe for an rc.d script: %q", k, v)
			}
		}
		script = rcdScript
	}

	tmpl, err := template.New("").Parse(script)
	if err != nil {
		return nil, err
	}
	var to = &struct {
		*Config
		Path string
	}{
		s.Config,
		path,
	}

	var buf bytes.Buffer
	if err = tmpl.Execute(&buf, to); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// writeInstallScript writes the rendered script with the 0555 mode rc.d
// scripts use on OpenBSD, removing the file again when any step fails.
func writeInstallScript(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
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
{{if .WorkingDirectory}}daemon_execdir="'{{.WorkingDirectory}}'"
{{end}}daemon_logger="daemon.info"

. /etc/rc.d/rc.subr

export IS_DAEMON=1
{{range $k, $v := .EnvVars}}export {{$k}}="{{$v}}"
{{end}}rc_bg=YES
rc_reload=NO

rc_cmd $1
`
