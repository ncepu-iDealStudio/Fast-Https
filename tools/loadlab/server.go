//go:build loadlab

// 仅用于隔离负载实验，供脚本在启动前核对监听地址。
package main

import (
	"fmt"
	"os"

	"fast-https/cmd"
	"fast-https/runtime/listener"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--loadlab-host" {
		fmt.Println(listener.BindHost)
		return
	}
	os.Exit(cmd.Run())
}
