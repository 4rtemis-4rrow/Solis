package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
)

type Config struct {
	Root      string
	Image     string
	Hostname  string
	Workdir   string
	MountProc bool
	ReadOnly  bool
	Command   []string
}

type exitCodeError int

func (e exitCodeError) Error() string {
	return fmt.Sprintf("container command exited with status %d", e)
}

func (e exitCodeError) ExitCode() int {
	return int(e)
}

func main() {
	cfg := &Config{}

	rootCmd := &cobra.Command{
		Use:           "solis [flags] -- command [args...]",
		Short:         "A lightweight Linux container runtime",
		Long:          "Solis is a lightweight Linux container runtime using Linux namespaces and custom root filesystems.",
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.ArbitraryArgs,

		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return cmd.Help()
			}

			cfg.Command = args

			if cfg.Root == "" && cfg.Image == "" {
				return fmt.Errorf("either --root or --image must be specified")
			}

			if cfg.Root != "" && cfg.Image != "" {
				return fmt.Errorf("--root and --image cannot be used together")
			}

			if os.Getenv("CONTAINER_INIT") == "1" && os.Getpid() == 1 {
				return child(cfg)
			}

			return runContainer(cfg)
		},
	}

	rootCmd.Flags().StringVarP(
		&cfg.Root, "root", "r", "", "Root filesystem directory",
	)

	rootCmd.Flags().StringVarP(
		&cfg.Image, "image", "i", "", "Filesystem image",
	)

	rootCmd.Flags().StringVar(
		&cfg.Hostname, "hostname", "solis", "Container hostname",
	)

	rootCmd.Flags().StringVarP(
		&cfg.Workdir, "workdir", "w", "/", "Working directory inside the container",
	)

	rootCmd.Flags().BoolVar(
		&cfg.MountProc, "mount-proc", true, "Mount procfs",
	)

	rootCmd.Flags().BoolVar(
		&cfg.ReadOnly, "read-only", false, "Mount filesystem read-only",
	)

	if err := rootCmd.Execute(); err != nil {
		var codeErr interface {
			ExitCode() int
		}

		if errors.As(err, &codeErr) {
			os.Exit(codeErr.ExitCode())
		}

		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			os.Exit(exitErr.ProcessState.ExitCode())
		}

		fmt.Fprintln(os.Stderr, "solis:", err)
		os.Exit(1)
	}
}

func containerEnv() []string {
	env := os.Environ()
	result := make([]string, 0, len(env))

	for _, entry := range env {
		if !strings.HasPrefix(entry, "CONTAINER_INIT=") {
			result = append(result, entry)
		}
	}

	return result
}

func runContainer(cfg *Config) error {
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locating executable: %w", err)
	}

	args := []string{
		"--root", cfg.Root,
		"--image", cfg.Image,
		"--hostname", cfg.Hostname,
		"--workdir", cfg.Workdir,
		fmt.Sprintf("--mount-proc=%t", cfg.MountProc),
	}

	if cfg.ReadOnly {
		args = append(args, "--read-only")
	}

	args = append(args, "--")
	args = append(args, cfg.Command...)

	cmd := exec.Command(executable, args...)

	cmd.Env = append(containerEnv(), "CONTAINER_INIT=1")

	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags: syscall.CLONE_NEWUTS |
			syscall.CLONE_NEWPID |
			syscall.CLONE_NEWNS,
	}

	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("starting container: %w", err)
	}

	signals := make(chan os.Signal, 8)

	signal.Notify(
		signals,
		syscall.SIGINT,
		syscall.SIGTERM,
		syscall.SIGHUP,
	)

	defer signal.Stop(signals)

	done := make(chan error, 1)

	go func() {
		done <- cmd.Wait()
	}()

	for {
		select {
		case sig := <-signals:
			if err := cmd.Process.Signal(sig); err != nil {
				return fmt.Errorf("forwarding signal: %w", err)
			}

		case err := <-done:
			return err
		}
	}
}

func child(cfg *Config) error {
	if err := syscall.Mount(
		"",
		"/",
		"",
		syscall.MS_PRIVATE|syscall.MS_REC,
		"",
	); err != nil {
		return fmt.Errorf("making mounts private: %w", err)
	}

	root := cfg.Root

	if cfg.Image != "" {
		var err error

		root, err = mountImage(cfg.Image, cfg.ReadOnly)
		if err != nil {
			return err
		}
	}

	root, err := filepath.Abs(root)
	if err != nil {
		return fmt.Errorf("resolving root filesystem: %w", err)
	}

	if err := syscall.Mount(
		root,
		root,
		"",
		syscall.MS_BIND|syscall.MS_REC,
		"",
	); err != nil {
		return fmt.Errorf("binding root filesystem: %w", err)
	}

	oldRoot := filepath.Join(root, ".pivot_root")

	if err := os.MkdirAll(oldRoot, 0o700); err != nil {
		return fmt.Errorf("creating old root directory: %w", err)
	}

	if cfg.MountProc {
		if err := os.MkdirAll(
			filepath.Join(root, "proc"),
			0o755,
		); err != nil {
			return fmt.Errorf("creating proc directory: %w", err)
		}
	}

	if cfg.ReadOnly {
		if err := syscall.Mount(
			"",
			root,
			"",
			syscall.MS_BIND|syscall.MS_REMOUNT|syscall.MS_RDONLY,
			"",
		); err != nil {
			return fmt.Errorf("remounting root read-only: %w", err)
		}
	}

	if err := syscall.Sethostname([]byte(cfg.Hostname)); err != nil {
		return fmt.Errorf("setting hostname: %w", err)
	}

	if err := syscall.PivotRoot(root, oldRoot); err != nil {
		return fmt.Errorf("pivoting root: %w", err)
	}

	if err := os.Chdir("/"); err != nil {
		return fmt.Errorf("changing root directory: %w", err)
	}

	if err := syscall.Unmount(
		"/.pivot_root",
		syscall.MNT_DETACH,
	); err != nil {
		return fmt.Errorf("unmounting old root: %w", err)
	}

	if err := os.RemoveAll("/.pivot_root"); err != nil {
		return fmt.Errorf("removing old root directory: %w", err)
	}

	if cfg.MountProc {
		if err := syscall.Mount(
			"proc",
			"/proc",
			"proc",
			syscall.MS_NOSUID|
				syscall.MS_NODEV|
				syscall.MS_NOEXEC,
			"",
		); err != nil {
			return fmt.Errorf("mounting procfs: %w", err)
		}
	}

	if err := os.Chdir(cfg.Workdir); err != nil {
		return fmt.Errorf("changing working directory: %w", err)
	}

	return supervise(cfg.Command)
}

type waitResult struct {
	pid    int
	status syscall.WaitStatus
	err    error
}

func supervise(command []string) error {
	path, err := exec.LookPath(command[0])
	if err != nil {
		return fmt.Errorf("locating command: %w", err)
	}

	pid, err := syscall.ForkExec(
		path,
		command,
		&syscall.ProcAttr{
			Env:   containerEnv(),
			Files: []uintptr{0, 1, 2},
		},
	)
	if err != nil {
		return fmt.Errorf("starting container process: %w", err)
	}

	signals := make(chan os.Signal, 8)

	signal.Notify(
		signals,
		syscall.SIGINT,
		syscall.SIGTERM,
		syscall.SIGHUP,
		syscall.SIGQUIT,
	)

	defer signal.Stop(signals)

	exits := make(chan waitResult)

	go func() {
		for {
			var status syscall.WaitStatus

			childPID, err := syscall.Wait4(
				-1,
				&status,
				0,
				nil,
			)

			if err == syscall.EINTR {
				continue
			}

			exits <- waitResult{
				pid:    childPID,
				status: status,
				err:    err,
			}

			if err != nil {
				return
			}
		}
	}()

	var mainStatus syscall.WaitStatus
	mainExited := false

	for {
		select {
		case sig := <-signals:
			if !mainExited {
				if s, ok := sig.(syscall.Signal); ok {
					_ = syscall.Kill(pid, s)
				}
			}

		case result := <-exits:
			if result.err != nil {
				if result.err == syscall.ECHILD && mainExited {
					if mainStatus.Exited() {
						code := mainStatus.ExitStatus()

						if code != 0 {
							return exitCodeError(code)
						}

						return nil
					}

					if mainStatus.Signaled() {
						return exitCodeError(
							128 + int(mainStatus.Signal()),
						)
					}

					return fmt.Errorf("container process exited unexpectedly")
				}

				return fmt.Errorf("waiting for container process: %w", result.err)
			}

			if result.pid == pid {
				mainStatus = result.status
				mainExited = true

				_ = syscall.Kill(-1, syscall.SIGKILL)
			}
		}
	}
}

func mountImage(image string, readOnly bool) (string, error) {
	return "", fmt.Errorf(
		"image mounting is not implemented yet: %s",
		image,
	)
}
