package main

import (
	"fmt"
	"os"
)

// prepareDataDir creates the data directory when it is missing and checks that
// this process can write to it, before anything opens the database. A fresh
// volume is initialized by the normal startup that follows; existing files are
// never changed here.
func prepareDataDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return dataDirError(dir, err)
	}

	probe, err := os.CreateTemp(dir, ".vessel-write-check-*")
	if err != nil {
		return dataDirError(dir, err)
	}

	name := probe.Name()
	closeErr := probe.Close()
	if err := os.Remove(name); err != nil {
		return dataDirError(dir, err)
	}

	if closeErr != nil {
		return dataDirError(dir, closeErr)
	}

	return nil
}

func dataDirError(dir string, err error) error {
	return fmt.Errorf(
		"the data directory %s cannot be written by UID %d and GID %d: %w. "+
			"Use a named Docker volume, or give a bind-mounted host directory to that user "+
			"(for example chown -R %d:%d <host directory>). Existing data was not changed",
		dir, os.Getuid(), os.Getgid(), err, os.Getuid(), os.Getgid(),
	)
}
