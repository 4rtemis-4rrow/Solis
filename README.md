# Solis

A lightweight, daemonless Linux container runtime written in Go.

Solis uses Linux namespaces and custom root filesystems to run isolated processes without requiring a background daemon.

## Features

- PID, UTS, and mount namespaces
- Custom root filesystems
- `pivot_root` filesystem isolation
- Procfs mounting
- Hostname isolation
- Basic PID 1 process supervision
- Read-only root filesystem support

## Requirements

- Linux
- Go
- Root privileges
- A Linux root filesystem

## Build

```bash
git clone git@github.com:4rtemis-4rrow/Solis.git
cd Solis
go build -o solis .
```

## Usage

```bash
sudo ./solis \
    --root ./alpine-rootfs \
    --hostname alpine \
    -- /bin/sh
```

### Options

| Flag | Description |
|---|---|
| `-r, --root` | Root filesystem directory |
| `-i, --image` | Filesystem image (not yet implemented) |
| `--hostname` | Container hostname |
| `-w, --workdir` | Working directory inside the container |
| `--mount-proc` | Mount procfs |
| `--read-only` | Mount root filesystem read-only |

## Root filesystem

Solis requires an existing Linux root filesystem.

For example, you can use an Alpine minirootfs:

```bash
mkdir alpine-rootfs

tar -xzf alpine-minirootfs.tar.gz \
    -C alpine-rootfs
```

Then launch it:

```bash
sudo ./solis --root ./alpine-rootfs -- /bin/sh
```

## Limitations

Solis is an early-stage project and is not intended for production use now or ever.

seriously, I made this because I was bored

Currently missing:

- User namespaces
- Network isolation
- Cgroups
- Seccomp
- Capability restrictions
- Loop device support for filesystem images
