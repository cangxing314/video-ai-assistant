//go:build !windows

package config

import "errors"

func readProtectedModelKey(string) (string, error) {
	return "", errors.New("model key files require Windows user protection")
}
