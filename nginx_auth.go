package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func nginxPasswordSet(path string) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	_, _, found := strings.Cut(strings.TrimSpace(string(raw)), ":")
	return found
}

func writeAtomicSecretFile(path string, raw []byte, mode os.FileMode) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".nginx-auth-")
	if err != nil {
		return err
	}
	name := temp.Name()
	defer os.Remove(name)
	if err = temp.Chmod(mode); err == nil {
		_, err = temp.Write(raw)
	}
	if err == nil {
		err = temp.Sync()
	}
	closeErr := temp.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(name, path)
}

func nginxEntry(user, password, currentPath string) (string, error) {
	if password == "" {
		raw, err := os.ReadFile(currentPath)
		if err != nil {
			return "", fmt.Errorf("修改 Nginx 用户名时请同时设置新密码")
		}
		_, hash, found := strings.Cut(strings.TrimSpace(string(raw)), ":")
		if !found || hash == "" {
			return "", fmt.Errorf("Nginx 凭据文件无效，请同时设置新密码")
		}
		return user + ":" + hash + "\n", nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	// The password is passed only over stdin. It never appears in argv, logs,
	// settings.json, or the generated bcrypt hash file's readable fields.
	command := exec.CommandContext(ctx, "htpasswd", "-iB", "-n", user)
	command.Stdin = strings.NewReader(password + "\n")
	output, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("无法生成 Nginx bcrypt 凭据；请确认已安装 apache2-utils")
	}
	entry := strings.TrimSpace(string(output))
	if !strings.HasPrefix(entry, user+":$2") {
		return "", fmt.Errorf("htpasswd 返回了无效结果")
	}
	return entry + "\n", nil
}

// prepareNginxUpdate writes the derived credential file first and returns a
// rollback function used if the main settings transaction subsequently fails.
func prepareNginxUpdate(current agentConfig, next runtimeSettings) (bool, func(), error) {
	path := current.nginxAuthPath()
	if next.Nginx.Password == "" && next.Nginx.User == current.Nginx.User {
		return false, func() {}, nil
	}
	old, readErr := os.ReadFile(path)
	if readErr != nil && !os.IsNotExist(readErr) {
		return false, func() {}, fmt.Errorf("无法读取现有 Nginx 凭据")
	}
	entry, err := nginxEntry(next.Nginx.User, next.Nginx.Password, path)
	if err != nil {
		return false, func() {}, err
	}
	if err = writeAtomicSecretFile(path, []byte(entry), 0640); err != nil {
		return false, func() {}, fmt.Errorf("无法写入 Nginx 凭据文件：%v", err)
	}
	rollback := func() {
		if readErr == nil {
			_ = writeAtomicSecretFile(path, old, 0640)
		} else {
			_ = os.Remove(path)
		}
	}
	return true, rollback, nil
}
