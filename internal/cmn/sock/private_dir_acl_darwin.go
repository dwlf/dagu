// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package sock

import (
	"encoding/binary"
	"fmt"
	"math"
	"runtime"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

// aclSingletonSize is KAUTH_FILESEC_SIZE(1) from Darwin sys/kauth.h.
const aclSingletonSize = 68

type darwinACL struct {
	read  func(int32, int32) uintptr
	free  func(uintptr) int32
	errno func() *uint32
	copy  func(*byte, uintptr, int) int
}

func loadDarwinACL() (darwinACL, error) {
	var api darwinACL
	for _, symbol := range []struct {
		name string
		fn   any
	}{
		{"acl_get_fd_np", &api.read},
		{"acl_free", &api.free},
		{"__error", &api.errno},
		{"acl_copy_ext", &api.copy},
	} {
		address, err := purego.Dlsym(purego.RTLD_DEFAULT, symbol.name)
		if err != nil {
			return darwinACL{}, fmt.Errorf("load Darwin ACL function %s: %w", symbol.name, err)
		}
		purego.RegisterFunc(symbol.fn, address)
	}
	return api, nil
}

func (api darwinACL) check(fd int, isSocketRoot bool) error {
	const extendedACL = 0x00000100 // ACL_TYPE_EXTENDED from Darwin sys/acl.h

	if fd < 0 || fd > math.MaxInt32 {
		return fmt.Errorf("invalid Darwin directory descriptor %d", fd)
	}

	// Darwin libc stores errno in thread-local memory.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	errno := api.errno()
	*errno = 0
	acl := api.read(int32(fd), extendedACL)
	if acl == 0 {
		if *errno != uint32(unix.ENOENT) {
			return fmt.Errorf("read extended ACL: %w", unix.Errno(*errno))
		}
		return nil
	}
	defer api.free(acl)
	if !isSocketRoot && api.isDenyDelete(acl) {
		return nil
	}
	return fmt.Errorf("use a directory without an extended ACL (only one unflagged deny-delete entry is allowed on an ancestor)")
}

func (api darwinACL) isDenyDelete(acl uintptr) bool {
	// A longer ACL cannot fit in this buffer and acl_copy_ext returns ERANGE.
	var data [aclSingletonSize]byte
	return api.copy(&data[0], acl, len(data)) == len(data) && denyDeleteACL(data)
}

func denyDeleteACL(data [aclSingletonSize]byte) bool {
	const (
		magic       = 0x012cc16d // KAUTH_FILESEC_MAGIC
		deny        = 2          // KAUTH_ACE_DENY
		deleteRight = 1 << 4     // KAUTH_VNODE_DELETE
	)

	// acl_copy_ext emits the Darwin kauth_filesec layout in big-endian
	// order. Compare complete flag words so unknown bits fail closed.
	return binary.BigEndian.Uint32(data[0:4]) == magic &&
		binary.BigEndian.Uint32(data[36:40]) == 1 && // ACL entry count
		binary.BigEndian.Uint32(data[40:44]) == 0 && // ACL-wide flags
		binary.BigEndian.Uint32(data[60:64]) == deny && // ACE kind and flags
		binary.BigEndian.Uint32(data[64:68]) == deleteRight
}
