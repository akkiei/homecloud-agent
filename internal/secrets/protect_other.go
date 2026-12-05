//go:build !windows

package secrets

// Encrypted is false on macOS and Linux, which are used only for
// development: the file is written with owner-only permissions but is not
// encrypted.
const Encrypted = false

func protect(plain []byte) ([]byte, error) { return plain, nil }

func unprotect(sealed []byte) ([]byte, error) { return sealed, nil }
