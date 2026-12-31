//go:build windows

package main

import (
	"bufio"
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

// consoleOwnedSolely 判断当前进程是否独自占有一个控制台窗口。
//
// 双击 exe 时 Windows 新建的控制台里只有本进程；从 cmd / PowerShell / 终端启动时，
// 控制台里还挂着父进程，GetConsoleProcessList 会返回大于 1 的值（未附加控制台时为 0）。
func consoleOwnedSolely() bool {
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	getConsoleProcessList := kernel32.NewProc("GetConsoleProcessList")
	var buf [16]uint32
	n, _, _ := getConsoleProcessList.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return n == 1
}

// holdConsole 在双击启动（窗口稍后会被关闭）时停住，让用户看清错误。
func holdConsole() {
	if !consoleOwnedSolely() {
		return
	}
	fmt.Print("\n按回车键关闭窗口…")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
}
