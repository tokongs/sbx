package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// account is the identity a shell runs as.
type account struct {
	name   string
	uid    uint32
	gid    uint32
	groups []uint32
	home   string
	shell  string
}

// resolveUser resolves a Dockerfile USER ("user", "uid", "user:group" or "uid:gid") against the guest's passwd and
// group files the way Docker does. An empty spec means root.
func resolveUser(spec, passwdPath, groupPath string) (account, error) {
	userPart, groupPart, hasGroup := strings.Cut(spec, ":")
	if userPart == "" {
		userPart = "0"
	}

	passwd, err := readColonFile(passwdPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return account{}, err
	}

	groups, err := readColonFile(groupPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return account{}, err
	}

	acct := account{home: "/"}

	// passwd fields: name:password:uid:gid:gecos:home:shell
	entry := findEntry(passwd, userPart, 2, 7)

	switch uid, err := strconv.ParseUint(userPart, 10, 32); {
	case entry != nil:
		acct.name, acct.home, acct.shell = entry[0], entry[5], entry[6]
		acct.uid = parseID(entry[2])
		acct.gid = parseID(entry[3])
	case err == nil:
		// A numeric user without a passwd entry runs with group 0, as in Docker.
		acct.uid = uint32(uid)
	default:
		return account{}, fmt.Errorf("user %q not found in %s", userPart, passwdPath)
	}

	if acct.name == "" && acct.uid == 0 {
		acct.name, acct.home = "root", "/root"
	}

	if hasGroup {
		// group fields: name:password:gid:members
		g := findEntry(groups, groupPart, 2, 4)

		switch gid, err := strconv.ParseUint(groupPart, 10, 32); {
		case g != nil:
			acct.gid = parseID(g[2])
		case err == nil:
			acct.gid = uint32(gid)
		default:
			return account{}, fmt.Errorf("group %q not found in %s", groupPart, groupPath)
		}
	}

	acct.groups = []uint32{acct.gid}

	if acct.name != "" && !hasGroup {
		for _, g := range groups {
			if len(g) >= 4 && slices.Contains(strings.Split(g[3], ","), acct.name) {
				if gid := parseID(g[2]); !slices.Contains(acct.groups, gid) {
					acct.groups = append(acct.groups, gid)
				}
			}
		}
	}

	acct.shell = pickShell(acct.shell)

	return acct, nil
}

// findEntry returns the entry whose name (field 0) or ID (field idField) is key and that has at least n fields.
func findEntry(entries [][]string, key string, idField, n int) []string {
	for _, e := range entries {
		if len(e) >= n && (e[0] == key || e[idField] == key) {
			return e
		}
	}

	return nil
}

// pickShell uses the account's shell if it can be run, and otherwise bash or sh.
func pickShell(shell string) string {
	base := filepath.Base(shell)
	candidates := []string{"/bin/bash", "/bin/sh"}

	if shell != "" && base != "nologin" && base != "false" {
		candidates = append([]string{shell}, candidates...)
	}

	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return c
		}
	}

	return "/bin/sh"
}

func readColonFile(path string) ([][]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var entries [][]string

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		entries = append(entries, strings.Split(line, ":"))
	}

	return entries, sc.Err()
}

func parseID(s string) uint32 {
	id, _ := strconv.ParseUint(s, 10, 32)
	return uint32(id)
}
