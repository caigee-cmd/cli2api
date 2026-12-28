//go:build !unix

package updater

// Non-Unix platforms, including Windows, do not expose the portable directory
// sync operation needed after rename. Preserve their existing rename behavior.
func syncDirectory(string) error {
	return nil
}
