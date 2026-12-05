//go:build !windows

package config

import "errors"

func readProtectedASRKey(string) (string, error) {
	return "", errors.New("ASR_MODEL_KEY_FILE requires Windows user protection")
}
