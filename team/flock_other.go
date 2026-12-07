//go:build !linux

package main

import (
	"errors"
	"os"
)

func lockVolume(string) (*os.File, error) {
	return nil, errors.New("run DBX Team in a Linux container")
}
