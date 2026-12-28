// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !darwin

package sock

import "errors"

func validatePrivateDir(_ string) error {
	return errors.New("private DAG-run socket directories are supported on macOS")
}
