//go:build loadlab

package listener

// 实验构建只允许在本机访问测试站点。
const BindHost = "127.0.0.1"
