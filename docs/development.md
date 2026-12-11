# kos-node 开发与测试

本页覆盖源码布局、测试入口与 envtest 前置。首页只保留读者入口与最小运行示例。

## 布局

| 路径 | 内容 |
|---|---|
| `cmd/kos-node/` | 进程入口：主机名即采集身份与写入对象名，按间隔执行采集轮次 |
| `internal/collector/` | 设备事实的写入：边界拒绝、同序列号去重与线格式；`SysfsSource` 读本机块设备 |
| `internal/agent/` | 采集循环：一轮失败只记录，下一轮照常采集 |
| `tests/acceptance/` | 保留的端到端用例，需要真实 kube-apiserver 与 etcd |

## 构建与测试

```bash
make verify      # gofmt + go vet
make coverage    # 跑单测并检查生产源码语句覆盖率 ≥80%（阈值可覆盖）
make test        # 全部测试（自动下载 envtest 二进制）
make acceptance  # 只跑 tests/acceptance，输出用例名
go build ./...   # 构建节点代理
```

单测住在被测包内，用内存控制面替身隔离集群；不需要 kube-apiserver。`make coverage` 的
分母是 `cmd/kos-node`、`internal/agent`、`internal/collector` 三个生产包，测试替身
`internal/clusterfake` 不计入；脚本 `scripts/check_coverage.py` 按精确的 covered/total 语句数
与阈值比较，不采用 `go tool cover` 四舍五入后的百分比。

`tests/acceptance` 使用 envtest 启动真实 kube-apiserver 与 etcd，安装的是 kosd 仓的对象定义；
环境变量 `KUBEBUILDER_ASSETS` 指向 envtest 二进制目录，`make test` 与 `make acceptance` 会
下载并设置。
