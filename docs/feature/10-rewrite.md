# 10. URL 重写与开发模式

状态：✅ 已实现

## 功能

`rewrite`：支持向客户端返回重定向，也支持在服务端改写路径并重新匹配路由。`devmod`：开发模式专用的静态服务变体。

## 使用

```json
{ "url": "/old", "type": "rewrite", "rewrite": "https://new.example.com/new" }
```

## 实现方案（modules/rewrite/rewrite.go）

- 外部重定向是默认模式。GET、HEAD 默认返回 302，其他方法默认返回 307，保留原请求方法和正文。可用 `rewrite_status` 指定 301、302、307 或 308。响应通过 `Location` 指向新地址。
- 内部改写在服务端重新匹配 location，客户端地址栏不变。目标必须以 `/` 开头，不能同时设置 `rewrite_status`。目标不带查询串时保留原查询串。

```json
{ "url": "/old", "type": "rewrite", "rewrite_mode": "internal", "rewrite": "/new" }
```

- `devmod`（`modules/dev_mod`）：DEVMOD 类型注册的处理变体，固定回 `this is dev mod`，用于本地确认路由是否命中，不读站点目录。

## 测试

`tests/`（rewrite 包随整体回归覆盖）。

## 已知限制

- 改写目标固定，不支持正则捕获组替换。每个请求最多内部改写 10 次，超过后返回 500。
