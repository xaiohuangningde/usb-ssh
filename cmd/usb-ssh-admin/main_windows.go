package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func main() {
	fmt.Println("USB SSH · 管理员启动。请在 Windows UAC 窗口确认。")
	if err := requestAdministrator(); err != nil {
		if errors.Is(err, windows.ERROR_CANCELLED) {
			return
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func requestAdministrator() error {
	if len(os.Args) != 1 {
		return errors.New("请在现场双击 USB-SSH-Admin.exe。")
	}
	launcher, err := os.Executable()
	if err != nil {
		return err
	}
	dir := filepath.Dir(launcher)
	assistant, err := assistantExecutable(dir)
	if err != nil {
		return err
	}
	verb, _ := windows.UTF16PtrFromString("runas")
	file, err := windows.UTF16PtrFromString(assistant)
	if err != nil {
		return err
	}
	args, _ := windows.UTF16PtrFromString("--admin-ssh")
	workdir, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, verb, file, args, workdir, 1)
}

func assistantExecutable(dir string) (string, error) {
	legacy := filepath.Join(dir, "USB-SSH-Assistant.exe")
	info, err := os.Stat(legacy)
	if err == nil && info.Mode().IsRegular() {
		return legacy, nil
	}
	if errors.Is(err, os.ErrNotExist) && filepath.Base(dir) == "程序" {
		root := filepath.Join(filepath.Dir(dir), "启动SSH.exe")
		if info, err := os.Lstat(root); err == nil && info.Mode().IsRegular() {
			return root, nil
		}
		return "", errors.New("找不到「程序」文件夹外的启动SSH.exe。请完整解压 U 盘包。")
	}
	return "", errors.New("同一目录下找不到 USB-SSH-Assistant.exe。请先解压整个 U 盘包。")
}
