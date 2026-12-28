// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package sock

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ebitengine/purego"
	"github.com/stretchr/testify/require"
)

func TestPrivateAddr(t *testing.T) {
	first := privateTestDir(t)
	second := privateTestDir(t)
	t.Cleanup(func() { privateDir = "" })

	const dag, run = "same-dag", "same-run"
	data := filepath.Join(first, "data")
	addr := Addr(data, dag, run)
	legacy := LegacyAddr(dag, run)
	require.Equal(t, "/tmp", filepath.Dir(addr))
	require.Equal(t, "/tmp", filepath.Dir(legacy))
	require.NotEqual(t, Addr(filepath.Join(second, "data"), dag, run), addr)

	for _, root := range []string{first, second} {
		t.Setenv("DAGU_SOCKET_DIR", root)
		require.NoError(t, ConfigurePrivateDir())
		require.Equal(t, filepath.Join(root, filepath.Base(addr)), Addr(data, dag, run))
		require.Equal(t, filepath.Join(root, filepath.Base(legacy)), LegacyAddr(dag, run))
	}
}

func TestInvalidPrivateDir(t *testing.T) {
	root := privateTestDir(t)
	link := filepath.Join(root, "link")
	require.NoError(t, os.Symlink(root, link))
	readOnly := filepath.Join(root, "read-only")
	require.NoError(t, os.Mkdir(readOnly, 0o500))
	t.Cleanup(func() {
		require.NoError(t, os.Remove(link))
		require.NoError(t, os.Remove(readOnly))
	})
	for _, test := range []struct {
		dir  string
		want string
	}{
		{"relative", "absolute, clean directory path"},
		{root + "/.", "absolute, clean directory path"},
		{filepath.Join(root, "missing"), "existing physical directory path"},
		{link, "physical directory path"},
		{readOnly, "mode 0700"},
		{filepath.Join(root, strings.Repeat("é", 25)), "at most 52 bytes"},
	} {
		require.ErrorContains(t, validatePrivateDir(test.dir), test.want)
	}
}

func TestAncestorACL(t *testing.T) {
	api, err := loadDarwinACL()
	require.NoError(t, err)
	parse, err := purego.Dlsym(purego.RTLD_DEFAULT, "acl_from_text")
	require.NoError(t, err)
	var parseACL func(string) uintptr
	purego.RegisterFunc(&parseACL, parse)

	const everyone = "group:ABCDEFAB-CDEF-ABCD-EFAB-CDEF0000000C:everyone:12:"
	for _, test := range []struct {
		name    string
		entries string
		want    bool
	}{
		{"DenyDelete", everyone + "deny:delete\n", true},
		{"Grant", everyone + "allow:delete\n", false},
		{"Inherited", everyone + "deny,inherited:delete\n", false},
		{"OtherRight", everyone + "deny:delete_child\n", false},
		{"SecondEntry", everyone + "deny:delete\n" + everyone + "allow:delete\n", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			acl := parseACL("!#acl 1\n" + test.entries)
			require.NotZero(t, acl)
			t.Cleanup(func() { api.free(acl) })
			require.Equal(t, test.want, api.isDenyDelete(acl))
		})
	}
}

func TestAncestorACLRejectsUnknownFlags(t *testing.T) {
	var data [aclSingletonSize]byte
	binary.BigEndian.PutUint32(data[0:4], 0x012cc16d)
	binary.BigEndian.PutUint32(data[36:40], 1)
	binary.BigEndian.PutUint32(data[60:64], 2)
	binary.BigEndian.PutUint32(data[64:68], 1<<4)
	require.True(t, denyDeleteACL(data))

	binary.BigEndian.PutUint32(data[60:64], 2|1<<31)
	require.False(t, denyDeleteACL(data))
	binary.BigEndian.PutUint32(data[60:64], 2)
	binary.BigEndian.PutUint32(data[40:44], 1<<31)
	require.False(t, denyDeleteACL(data))
}

func privateTestDir(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("/private/tmp", "dagu-")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, os.Remove(root)) })
	return root
}
