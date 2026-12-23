package main

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func main() {
	libraryPath := flag.String("library", "", "path to compiled shared library")
	archivePath := flag.String("archive", "", "path to output zip archive")
	checksumPath := flag.String("checksum", "", "path to output sha256 file")
	flag.Parse()

	if *libraryPath == "" || *archivePath == "" || *checksumPath == "" {
		fmt.Fprintln(os.Stderr, "library, archive, and checksum flags are required")
		os.Exit(1)
	}
	data, err := packageLibrary(*libraryPath, *archivePath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	sum := sha256.Sum256(data)
	line := fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), filepath.Base(*archivePath))
	if err := os.WriteFile(*checksumPath, []byte(line), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func packageLibrary(libraryPath, archivePath string) ([]byte, error) {
	lib, err := os.Open(libraryPath)
	if err != nil {
		return nil, err
	}
	defer lib.Close()

	info, err := lib.Stat()
	if err != nil {
		return nil, err
	}
	archive, err := os.Create(archivePath)
	if err != nil {
		return nil, err
	}
	writer := zip.NewWriter(archive)
	hdr, err := zip.FileInfoHeader(info)
	if err != nil {
		_ = archive.Close()
		return nil, err
	}
	hdr.Name = filepath.Base(libraryPath)
	hdr.Method = zip.Deflate
	hdr.SetMode(0o755)
	entry, err := writer.CreateHeader(hdr)
	if err != nil {
		_ = archive.Close()
		return nil, err
	}
	if _, err := io.Copy(entry, lib); err != nil {
		_ = archive.Close()
		return nil, err
	}
	if err := writer.Close(); err != nil {
		_ = archive.Close()
		return nil, err
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(archivePath)
}
