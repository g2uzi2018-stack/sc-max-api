//go:build !windows

package main

// holdConsole 在非 Windows 平台不做任何事：终端窗口不会因为进程退出而消失。
func holdConsole() {}
