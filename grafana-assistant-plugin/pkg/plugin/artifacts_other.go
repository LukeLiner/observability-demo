//go:build !linux

package plugin

import "os"

// This runtime ships for Linux. Fail closed where openat is unavailable.
func (d outputDir) open(bool) (*os.File, error)              { return nil, os.ErrInvalid }
func openArtifact(*os.File, string) (*os.File, int64, error) { return nil, 0, os.ErrInvalid }
func saveMarkdown(*os.File, string) error                    { return os.ErrInvalid }
