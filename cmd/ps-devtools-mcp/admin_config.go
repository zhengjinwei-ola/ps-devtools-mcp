package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"syscall"
)

type adminSettings struct {
	Socket     string `json:"socket"`
	Origin     string `json:"origin"`
	MySQLDSN   string `json:"mysql_dsn"`
	LocalToken string `json:"-"`
}

func loadAdminSettings() (adminSettings, error) {
	path := os.Getenv("PS_DEVTOOLS_ADMIN_CONFIG")
	if path == "" {
		return adminSettings{
			Socket: os.Getenv("PS_DEVTOOLS_ADMIN_SOCKET"), Origin: os.Getenv("PS_DEVTOOLS_ADMIN_ORIGIN"),
			MySQLDSN: os.Getenv("PS_DEVTOOLS_ADMIN_MYSQL_DSN"), LocalToken: os.Getenv("PS_DEVTOOLS_ADMIN_LOCAL_TOKEN"),
		}, nil
	}
	return readAdminSettings(path)
}

func readAdminSettings(path string) (adminSettings, error) {
	const maxSize = 16 << 10
	// Open without following the final symlink, then check the descriptor we read.
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return adminSettings{}, errors.New("cannot open private admin config file")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return adminSettings{}, errors.New("admin config must be a private regular file (mode 0600 or 0400)")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxSize+1))
	if err != nil || len(data) > maxSize {
		return adminSettings{}, errors.New("cannot read admin config or file exceeds 16 KiB")
	}
	var settings adminSettings
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&settings) != nil || decoder.Decode(new(any)) != io.EOF {
		return adminSettings{}, errors.New("invalid admin config JSON")
	}
	if strings.TrimSpace(settings.Socket) == "" || strings.TrimSpace(settings.Origin) == "" || strings.TrimSpace(settings.MySQLDSN) == "" {
		return adminSettings{}, errors.New("admin config requires socket, origin and mysql_dsn")
	}
	return settings, nil
}
