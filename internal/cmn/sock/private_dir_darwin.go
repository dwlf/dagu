// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package sock

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func validatePrivateDir(root string) error {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return fmt.Errorf("use an absolute, clean directory path")
	}

	// Darwin's sockaddr_un needs a terminating NUL after the path.
	maxRootLength := len(unix.RawSockaddrUnix{}.Path) - 1 - 1 - maxSocketNameLength
	if len(root) > maxRootLength {
		return fmt.Errorf("use a directory path of at most %d bytes for Darwin Unix sockets", maxRootLength)
	}
	if root == "/" {
		return fmt.Errorf("use a dedicated directory owned by the effective user")
	}

	acl, err := loadDarwinACL()
	if err != nil {
		return err
	}
	return inspectSocketPath(root, acl.check)
}

func inspectSocketPath(root string, checkACL func(int, bool) error) error {
	const flags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := unix.Open("/", flags, 0)
	if err != nil {
		return fmt.Errorf("open /: %w", err)
	}
	defer func() { _ = unix.Close(fd) }()

	uid := int64(os.Geteuid())
	path := "/"
	for name := range strings.SplitSeq(strings.TrimPrefix(root, "/"), "/") {
		if err := inspectSocketDirectory(fd, uid, false, checkACL); err != nil {
			return fmt.Errorf("ancestor %q: %w", path, err)
		}
		path = filepath.Join(path, name)
		next, err := unix.Openat(fd, name, flags, 0)
		if err != nil {
			return fmt.Errorf("use an existing physical directory path, opening %q: %w", path, err)
		}
		_ = unix.Close(fd)
		fd = next
	}
	return inspectSocketDirectory(fd, uid, true, checkACL)
}

func inspectSocketDirectory(fd int, uid int64, isSocketRoot bool, checkACL func(int, bool) error) error {
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return fmt.Errorf("inspect directory: %w", err)
	}
	if isSocketRoot {
		if int64(stat.Uid) != uid {
			return fmt.Errorf("use a directory owned by the effective user (UID %d)", uid)
		}
		if stat.Mode&0o7777 != 0o700 {
			return fmt.Errorf("use a directory with mode 0700")
		}
	} else if err := inspectSocketAncestor(stat, uid); err != nil {
		return err
	}

	var volume unix.Statfs_t
	if err := unix.Fstatfs(fd, &volume); err != nil {
		return fmt.Errorf("inspect mounted filesystem: %w", err)
	}
	if volume.Flags&unix.MNT_LOCAL == 0 || volume.Flags&unix.MNT_IGNORE_OWNERSHIP != 0 {
		return fmt.Errorf("use a local filesystem that enforces ownership")
	}
	return checkACL(fd, isSocketRoot)
}

func inspectSocketAncestor(stat unix.Stat_t, uid int64) error {
	if stat.Uid != 0 && int64(stat.Uid) != uid {
		return fmt.Errorf("use ancestors owned by root or the effective user (UID %d)", uid)
	}
	// In a sticky directory an untrusted user cannot replace the next component,
	// whose owner is independently checked before the walk continues.
	if stat.Mode&0o022 != 0 && stat.Mode&unix.S_ISVTX == 0 {
		return fmt.Errorf("directory is writable by other users without the sticky bit")
	}
	return nil
}
