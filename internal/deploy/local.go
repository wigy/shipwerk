package deploy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/wigy/shipwerk/internal/store"
)

// A local target lives in its directory:
//
//	src/        the repository checked out at the deployed commit
//	server.pid  the running server's process id (its own process group)
//	server.log  the server's output, appended per start

// local deploys on this machine: check the commit out, stop the running
// server, build and start the new one. The server runs detached, so it
// keeps running when Shipwerk stops.
func (d *Deployer) local(ctx context.Context, t store.DeployTarget, commit, ver string, otel []string, out *logWriter) error {
	timeout := d.Timeout
	if timeout == 0 {
		timeout = 30 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	src := filepath.Join(t.Dir, "src")
	if err := os.MkdirAll(t.Dir, 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(src, ".git")); err != nil {
		out.Printf("Cloning into %s\n", src)
		if _, err := git(ctx, t.Dir, "clone", "--quiet", "--no-checkout", t.LocalPath, src); err != nil {
			return err
		}
	}
	// The agent checkout has the commit under origin/<branch>, or for a
	// job not merged yet on its branch; tags make builds that read their
	// version from Git see release tags.
	if _, err := git(ctx, src, "fetch", "--quiet", "--tags", "--force", t.LocalPath,
		"+refs/remotes/origin/*:refs/remotes/origin/*", "+refs/heads/*:refs/remotes/checkout/*"); err != nil {
		return err
	}
	if _, err := git(ctx, src, "checkout", "--quiet", "--force", "--detach", commit); err != nil {
		return err
	}
	env := append(os.Environ(), "APP_VERSION="+ver, "VERSION="+ver)
	env = append(env, otel...)
	if port := urlPort(t.URL); port != "" {
		env = append(env, "PORT="+port)
	}
	if t.BuildCmd != "" {
		out.Printf("$ %s\n", t.BuildCmd)
		cmd := exec.CommandContext(ctx, "sh", "-c", t.BuildCmd)
		cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = src, env, out, out
		cmd.WaitDelay = 10 * time.Second
		if err := cmd.Run(); err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("the build was stopped or took longer than %s", timeout)
			}
			return fmt.Errorf("the build failed: %v (see the log)", err)
		}
	}
	if err := stopLocal(t.Dir, out); err != nil {
		return err
	}
	return startLocal(t, src, ver, env, out)
}

func urlPort(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

// stopLocal stops the server a previous deployment started, if it runs.
func stopLocal(dir string, out *logWriter) error {
	pidFile := filepath.Join(dir, "server.pid")
	b, err := os.ReadFile(pidFile)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 1 {
		return os.Remove(pidFile)
	}
	if alive(pid) {
		out.Printf("Stopping the running server (pid %d)\n", pid)
		signalGroup(pid, false)
		for i := 0; i < 100 && alive(pid); i++ {
			time.Sleep(100 * time.Millisecond)
		}
		if alive(pid) {
			out.Printf("It didn't stop in 10s; killing it\n")
			signalGroup(pid, true)
			time.Sleep(200 * time.Millisecond)
		}
	}
	return os.Remove(pidFile)
}

// startLocal starts the server detached, its output appended to
// server.log, and records its pid.
func startLocal(t store.DeployTarget, src, ver string, env []string, out *logWriter) error {
	logPath := filepath.Join(t.Dir, "server.log")
	logf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	fmt.Fprintf(logf, "\n--- %s: starting %s\n", time.Now().UTC().Format(time.RFC3339), ver)
	out.Printf("$ %s\n", t.StartCmd)
	cmd := exec.Command("sh", "-c", t.StartCmd)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = src, env, logf, logf
	detach(cmd)
	if err := cmd.Start(); err != nil {
		logf.Close()
		return fmt.Errorf("starting the server: %v", err)
	}
	go func() { cmd.Wait(); logf.Close() }() // reap it when it ends
	out.Printf("Started (pid %d); its output goes to %s\n", cmd.Process.Pid, logPath)
	return os.WriteFile(filepath.Join(t.Dir, "server.pid"), []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0o644)
}

// localExited reports, after a failed health check, whether the server
// ended, with the tail of its log.
func localExited(t store.DeployTarget) string {
	b, err := os.ReadFile(filepath.Join(t.Dir, "server.pid"))
	if err != nil {
		return ""
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if pid > 1 && alive(pid) {
		return ""
	}
	return "the server exited right after starting (see the log)"
}

func tail(path string, lines int) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	b, _ := io.ReadAll(f)
	parts := bytes.Split(bytes.TrimRight(b, "\n"), []byte("\n"))
	if len(parts) > lines {
		parts = parts[len(parts)-lines:]
	}
	return string(bytes.Join(parts, []byte("\n")))
}

// PortInUse reports whether something already listens on the URL's port
// on this machine.
func PortInUse(raw string) bool {
	port := urlPort(raw)
	if port == "" {
		return false
	}
	c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", port), 300*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}
