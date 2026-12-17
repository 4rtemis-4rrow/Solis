package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
)

const (
	msLoop = 0x4000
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

			if os.Getenv("CONTAINER_INIT") == "1" {
				return child(cfg)
			}

			return runContainer(cfg)
		},
	}

	rootCmd.Flags().StringVarP(
		&cfg.Root,
		"root",
		"r",
		"",
		"Root filesystem directory",
	)

	rootCmd.Flags().StringVarP(
		&cfg.Image,
		"image",
		"i",
		"",
		"Filesystem image (SquashFS or ext4)",
	)

	rootCmd.Flags().StringVar(
		&cfg.Hostname,
		"hostname",
		"solis",
		"Container hostname",
	)

	rootCmd.Flags().StringVarP(
		&cfg.Workdir,
		"workdir",
		"w",
		"/",
		"Working directory inside the container",
	)

	rootCmd.Flags().BoolVar(
		&cfg.MountProc,
		"mount-proc",
		true,
		"Mount procfs",
	)

	rootCmd.Flags().BoolVar(
		&cfg.ReadOnly,
		"read-only",
		false,
		"Mount filesystem read-only",
	)

	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "solis:", err)
		os.Exit(1)
	}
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
	}

	if cfg.MountProc {
		args = append(args, "--mount-proc")
	}

	if cfg.ReadOnly {
		args = append(args, "--read-only")
	}

	args = append(args, "--")
	args = append(args, cfg.Command...)

	cmd := exec.Command(executable, args...)

	cmd.Env = append(os.Environ(), "CONTAINER_INIT=1")

	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags: syscall.CLONE_NEWUTS |
			syscall.CLONE_NEWPID |
			syscall.CLONE_NEWNS,
	}

	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	return cmd.Run()
}

func child(cfg *Config) error {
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
		"",
		"/",
		"",
		syscall.MS_PRIVATE|syscall.MS_REC,
		"",
	); err != nil {
		return fmt.Errorf("making mounts private: %w", err)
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

	if err := os.MkdirAll(oldRoot, 0700); err != nil {
		return fmt.Errorf("creating old root directory: %w", err)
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
		return fmt.Errorf("removing old root: %w", err)
	}

	if cfg.MountProc {
		if err := os.MkdirAll("/proc", 0755); err != nil {
			return fmt.Errorf("creating proc directory: %w", err)
		}

		if err := syscall.Mount(
			"proc",
			"/proc",
			"proc",
			0,
			"",
		); err != nil {
			return fmt.Errorf("mounting procfs: %w", err)
		}
	}

	if err := os.Chdir(cfg.Workdir); err != nil {
		return fmt.Errorf("changing working directory: %w", err)
	}

	if err := syscall.Exec(
		cfg.Command[0],
		cfg.Command,
		os.Environ(),
	); err != nil {
		return fmt.Errorf("executing command: %w", err)
	}

	return nil
}

func mountImage(image string, readOnly bool) (string, error) {
	absImage, err := filepath.Abs(image)
	if err != nil {
		return "", fmt.Errorf("resolving image path: %w", err)
	}

	mountPoint, err := os.MkdirTemp("", "solis-rootfs-*")
	if err != nil {
		return "", fmt.Errorf("creating image mountpoint: %w", err)
	}

	var flags uintptr = syscall.MS_NODEV

	extension := strings.ToLower(filepath.Ext(absImage))

	switch extension {
	case ".squashfs", ".sqsh":
		flags |= syscall.MS_RDONLY

		err = syscall.Mount(
			absImage,
			mountPoint,
			"squashfs",
			flags,
			"",
		)

	case ".ext4", ".img":
		if readOnly {
			flags |= syscall.MS_RDONLY
		}

		err = syscall.Mount(
			absImage,
			mountPoint,
			"ext4",
			flags|msLoop,
			"",
		)

	default:
		os.Remove(mountPoint)

		return "", fmt.Errorf(
			"unsupported filesystem image: %s",
			extension,
		)
	}

	if err != nil {
		os.Remove(mountPoint)

		return "", fmt.Errorf("mounting image: %w", err)
	}

	return mountPoint, nil
}
