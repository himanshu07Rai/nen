// Package container models nen containers and owns their on-disk state.
package container

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var idRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,30}$`)

// Spec is the immutable description of a container.
type Spec struct {
	ID       string   `json:"id"`
	Rootfs   string   `json:"rootfs"`   // absolute path to a prepared root filesystem
	Command  []string `json:"command"`  // argv inside the container
	Env      []string `json:"env"`      // "K=V" entries; PATH is added if absent
	Hostname string   `json:"hostname"` // UTS hostname, defaults to ID
	MemMax   int64    `json:"mem_max"`  // bytes; 0 = unlimited
	CPUMax   string   `json:"cpu_max"`  // cgroup v2 cpu.max, e.g. "50000 100000"
	PidsMax  int64    `json:"pids_max"` // 0 = unlimited
}

func (s Spec) Validate() error {
	if !idRe.MatchString(s.ID) {
		return fmt.Errorf("invalid id %q: use 2-31 chars of [a-z0-9-]", s.ID)
	}
	if !filepath.IsAbs(s.Rootfs) {
		return fmt.Errorf("rootfs must be absolute, got %q", s.Rootfs)
	}
	if _, err := os.Stat(filepath.Join(s.Rootfs, "bin", "sh")); err != nil {
		return fmt.Errorf("rootfs %q has no bin/sh: %w", s.Rootfs, err)
	}
	if len(s.Command) == 0 {
		return errors.New("command is required")
	}
	if s.MemMax < 0 {
		return errors.New("mem_max must be >= 0")
	}
	if s.PidsMax < 0 {
		return errors.New("pids_max must be >= 0")
	}
	return nil
}

// EnvOrDefault returns the container env with PATH and HOSTNAME filled in.
func (s Spec) EnvOrDefault() []string {
	env := append([]string{}, s.Env...)
	have := func(k string) bool {
		for _, e := range env {
			if strings.HasPrefix(e, k+"=") {
				return true
			}
		}
		return false
	}
	if !have("PATH") {
		env = append(env, "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	}
	if !have("HOSTNAME") {
		env = append(env, "HOSTNAME="+s.HostnameOrID())
	}
	return env
}

// HostnameOrID returns the UTS hostname to use.
func (s Spec) HostnameOrID() string {
	if s.Hostname != "" {
		return s.Hostname
	}
	return s.ID
}

// State is the persisted lifecycle record for one container.
type State struct {
	ID         string    `json:"id"`
	Spec       Spec      `json:"spec"`
	Status     Status    `json:"status"`
	PID        int       `json:"pid"`
	ExitCode   int       `json:"exit_code"`
	Restarts   int       `json:"restarts"`
	LastError  string    `json:"last_error,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	StartedAt  time.Time `json:"started_at,omitempty"`
	StoppedAt  time.Time `json:"stopped_at,omitempty"`
	CgroupPath string    `json:"cgroup_path,omitempty"`
}

// Status is the lifecycle state of a container.
type Status string

const (
	StatusCreated Status = "created"
	StatusRunning Status = "running"
	StatusStopped Status = "stopped"
	StatusFailed  Status = "failed"
)
