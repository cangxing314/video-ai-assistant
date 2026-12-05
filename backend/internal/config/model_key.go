package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

func loadModelKey(envFile string, get func(string) string, keyName, fileName string) (string, error) {
	key := strings.TrimSpace(get(keyName))
	path := strings.TrimSpace(get(fileName))
	if path == "" {
		return key, nil
	}
	if key != "" {
		return "", errors.New("configure only one of " + keyName + " and " + fileName)
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(filepath.Dir(envFile), path)
	}
	key, err := readProtectedModelKey(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", fileName, err)
	}
	return key, nil
}
