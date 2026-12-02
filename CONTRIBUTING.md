# 参与开发

欢迎 issue 和 PR。

## 开发环境

- Go 1.27.4 或更新（`go.mod` 的 `go 1.27.4` 即工具链要求）。
- 在 macOS 上运行开发版：`go tool mygo dev`。
- 构建、探针与测试的详细说明见 [docs/development.md](docs/development.md)。

## 提交前检查

```sh
gofmt -l .
go vet ./...
go test ./...
```

测试只用本地夹具，不访问网络，也不包含真实片源地址。

## 代码约定

- 不要把真实片源、默认配置或配置地址写进仓库，示例一律用 `example.com`。
- 改动走 PR，不要直接推 `main`。
- 一个 PR 只做一件事，提交信息写清改了什么、为什么改。
