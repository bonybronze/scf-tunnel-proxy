package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"
)

// builtinCredentials is deliberately short. The point is a small ordered spray,
// not a username x password product. The first accepted pair stops the node.
var builtinCredentials = []Credential{
	{User: "admin", Pass: "admin"},
	{User: "admin", Pass: "123456"},
	{User: "root", Pass: "root"},
	{User: "user", Pass: "user"},
	{User: "test", Pass: "test"},
	{User: "guest", Pass: "guest"},
}

// loadCredentials reads an ordered "username:password" file. A line without a
// colon is treated as a username with an empty password. Comments and duplicate
// pairs are ignored. The list is capped at max pairs.
func loadCredentials(path string, max int) ([]Credential, error) {
	if max < 1 {
		return nil, fmt.Errorf("max credentials must be at least 1")
	}
	if path == "" {
		out := append([]Credential(nil), builtinCredentials...)
		if len(out) > max {
			out = out[:max]
		}
		return out, nil
	}

	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open credentials: %w", err)
	}
	defer file.Close()

	var out []Credential
	seen := make(map[string]struct{})
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		user, pass, ok := strings.Cut(line, ":")
		if !ok {
			user, pass = line, ""
		}
		user = strings.TrimSpace(user)
		if user == "" || len(user) > 255 || len(pass) > 255 {
			continue
		}
		key := user + "\x00" + pass
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, Credential{User: user, Pass: pass})
		if len(out) >= max {
			break
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read credentials: %w", err)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("credentials file %s contains no usable entries", path)
	}
	return out, nil
}
