// Command serve supervises the two unprivileged processes in the Docker image.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/app"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
)

const (
	syncUID  = 10001
	nginxUID = 101
	nginxDir = "/dev/shm/nginx"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		slog.Error("Soukarr stopped", "error", err)
		os.Exit(1)
	}
}

func child(ctx context.Context, uid uint32, path string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: uid}}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 8 * time.Second
	return cmd
}

func run(parent context.Context) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	// Plain docker run provides /dev/shm. Prefer a separate download tmpfs when mounted.
	tmp := "/dev/shm/private"
	var fs syscall.Statfs_t
	if syscall.Statfs("/tmp", &fs) == nil && fs.Type == 0x01021994 { // TMPFS_MAGIC
		tmp = "/tmp/private"
	}
	if err := os.Mkdir(tmp, 0700); err != nil {
		return err
	}
	if err := os.Chown(tmp, syncUID, syncUID); err != nil {
		return err
	}
	sync := child(ctx, syncUID, "/soukarr", os.Args[1:]...)
	sync.Env = append(os.Environ(), "TMPDIR="+tmp)
	if len(os.Args) > 1 {
		return sync.Run()
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if err := setupTLS(cfg.StoreURL, "/etc/nginx/certs", nginxDir); err != nil {
		return fmt.Errorf("TLS setup: %w", err)
	}
	if err := os.Chown(nginxDir, nginxUID, nginxUID); err != nil {
		return err
	}

	// Each container starts with an empty tmpfs. Wait for both atomic publications.
	if err := sync.Start(); err != nil {
		return err
	}
	done := make(chan error, 2)
	go func() { done <- wait(ctx, sync) }()
	for app.Ready() != nil {
		select {
		case err := <-done:
			return err
		case <-time.After(100 * time.Millisecond):
		}
	}

	nginx := child(ctx, nginxUID, "/usr/sbin/nginx", "-e", "stderr")
	nginx.Env = []string{} // Never pass source credentials, proxies or tokens to Nginx.
	if err := nginx.Start(); err != nil {
		cancel()
		<-done
		return err
	}
	go func() { done <- wait(ctx, nginx) }()
	// Either process exiting ends the container. Always reap both children.
	err = <-done
	cancel()
	<-done
	return err
}

func wait(ctx context.Context, cmd *exec.Cmd) error {
	err := cmd.Wait()
	if ctx.Err() != nil {
		return nil
	}
	if err == nil {
		return fmt.Errorf("%s exited unexpectedly", cmd.Path)
	}
	return fmt.Errorf("%s: %w", cmd.Path, err)
}
