package config

import (
	"errors"
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

func readProtectedModelKey(path string) (string, error) {
	sealed, err := os.ReadFile(path)
	if err != nil || len(sealed) == 0 || len(sealed) > 4096 {
		return "", errors.New("could not read the Windows-protected model key")
	}
	input := windows.DataBlob{Size: uint32(len(sealed)), Data: &sealed[0]}
	var output windows.DataBlob
	if err := windows.CryptUnprotectData(&input, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &output); err != nil {
		return "", errors.New("could not decrypt the model key as the current Windows user")
	}
	defer windows.LocalFree(windows.Handle(uintptr(unsafe.Pointer(output.Data))))
	plain := unsafe.Slice(output.Data, int(output.Size))
	defer clear(plain)
	key := strings.TrimSpace(string(plain))
	if key == "" {
		return "", errors.New("the protected model key is empty")
	}
	return key, nil
}
