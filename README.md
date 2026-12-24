# kos-node

KOS 平台项目：每节点代理 — 采集本节点设备事实并写入名字等于自身主机名的 NodeDevice。

- 设计：`tsic/kos-design` 仓的 `kos-node/`（范围、契约、验收、决策记录）。
- 每节点一个实例；只写自身主机名的 NodeDevice，不写其他对象的 spec、status 或标记。

## 边界

- 只写名字等于自身主机名的 NodeDevice，`spec.node` 等于对象名（NODE-C-37）。
- 越界写入由 kosd 的校验器标记无效；陈旧与回收、设备视图由 kosd 承担，本项目不实现第二套。
- 四层事实各自独立上报：硬件存在、Linux 已识别、驱动就绪由本机 sysfs 证明；发布为可调度资源由
  发布该设备的系统写入，本阶段没有发布者，采集器不置真。
- 占用按内核的持有关系判定：设备被阵列或设备映射器持有时标为占用，来源是持有它的子系统，
  空闲条目不携带该结构。

## 取得与前置

源码构建：

```bash
go build ./cmd/kos-node
```

本仓不发布预构建二进制。镜像由 CI 在 `main` 推送时发布 `ghcr.io/tsic404/kos-node:sha-<7 位提交>`
与 `:main`，显式推送 `v*` 标签时再改挂同名版本标签；`kosadm install` 渲染的默认引用
`ghcr.io/tsic404/kos-node:v0.1.0` 需要 `v0.1.0` 标签已发布。标签、digest 与首次推送后把包设为
public 的一次性步骤见 kosd 的[发布页](https://github.com/tsic404/kosd/blob/main/docs/release.md)。
安装前仍可本地构建并推送镜像，再用 `--node-agent-image` 指向可拉取的引用：

```bash
docker build --build-arg VERSION=<版本> --build-arg REVISION="$(git rev-parse HEAD)" \
  -t kos-node:<版本> .
```

运行需要：

- 集群已安装 kosd 的 `NodeDevice` 对象定义（`nodedevices.kos.tsic.top`）。
- 对 `kos.tsic.top` 的 `nodedevices` 有 `get`、`create`、`update`、`patch` 权限；安装渲染的
  ClusterRole 只授予这一项。
- 能读取本机 `/sys`（或通过 `--sysfs` 指向等价目录）。
- 每节点一个实例；进程以主机名作为采集身份和对象名，主机名须是合法的 DNS 子域。

`kosadm install` 把代理渲染成 DaemonSet：`hostNetwork: true`、把宿主 `/sys` 只读挂到
`/host/sys`、参数 `-sysfs=/host/sys`，并以只授予 NodeDevice 的 ServiceAccount 运行。

## 最小安全操作：合成 NodeDevice

只在一个一次性、可删除的测试集群执行；不要在现有业务集群或日常 kubeconfig 上操作。先导出本机
kosd 检出路径 `export KOSD_CHECKOUT=/path/to/kosd`，把整块保存为脚本执行（例如 `bash smoke.sh`）。
脚本用带引号的 `"$kosd_dir/config/crd/"` 传给 `kubectl apply -f`；不要写成 `<kosd>/config/crd/`，
Bash 会把尖括号当重定向。`set -eu` 让创建、预检、采集或读回失败立即停止；只有
`k3d cluster create` 成功后才置 `created=1`，`trap` 仅在此后删除集群，创建失败不按名称删除任何
集群；`trap` 同时删除私有目录。`KUBECONFIG` 在创建集群之前指向本次私有临时目录，因此 k3d 不改写
日常配置或当前上下文。删除由该测试身份执行（一次性集群管理员），不扩大正式代理 RBAC——安装渲染的
ClusterRole 仍只有 `get/create/update/patch`。

```bash
set -eu
work=$(mktemp -d)
export KUBECONFIG="$work/kubeconfig"
cluster="kos-node-doc-smoke-$$"
created=0
kosd_dir=${KOSD_CHECKOUT:?先 export KOSD_CHECKOUT 为本机 kosd 检出路径}
[ -d "$kosd_dir/config/crd" ] || { echo "kosd_dir/config/crd not found: $kosd_dir"; exit 1; }
trap 'if [ "$created" = 1 ]; then k3d cluster delete "$cluster" >/dev/null 2>&1 || true; fi; rm -rf "$work"' EXIT

# 1. 一次性集群，并先把 kosd 的 config/crd/ 装进去
k3d cluster create "$cluster" --no-lb --wait
created=1
kubectl apply -f "$kosd_dir/config/crd/"

# 2. 硬预检：同名对象必须 NotFound；存在、CRD 缺失或 API 错误都停止
kubectl get crd nodedevices.kos.tsic.top
if out=$(kubectl get nodedevice "$(hostname)" 2>&1); then
  echo "同名 NodeDevice 已存在，停止：$out"; exit 1
fi
case "$out" in
  *NotFound*) ;;
  *) echo "预检失败（不是 NotFound）：$out"; exit 1 ;;
esac

# 3. 合成 sysfs 树并跑一轮采集；所有产物在私有目录
root="$work/sysfs"
mkdir -p "$root"/{block,devices/sda/holders,devices/hardware/sda,devices/sdb/holders,bus/scsi/drivers/sd}
ln -s "$root/devices/sda" "$root/block/sda"
ln -s "$root/devices/hardware/sda" "$root/devices/sda/device"
ln -s "$root/bus/scsi/drivers/sd" "$root/devices/hardware/sda/driver"
printf 'DISK-1\n' > "$root/devices/hardware/sda/serial"
printf 'Model X\n' > "$root/devices/hardware/sda/model"
ln -s "$root/devices/sdb" "$root/block/sdb"

go build -o "$work/kos-node" ./cmd/kos-node
"$work/kos-node" --once --sysfs "$root" --kubeconfig "$KUBECONFIG"

# 4. 读回
kubectl get nodedevice "$(hostname)" -o yaml

# 5. 只有预检 NotFound 且本轮读回成功后才删除该对象，并再次确认 NotFound
kubectl delete nodedevice "$(hostname)"
if out=$(kubectl get nodedevice "$(hostname)" 2>&1); then
  echo "清理失败：对象仍存在：$out"; exit 1
fi
case "$out" in
  *NotFound*) ;;
  *) echo "清理校验失败（不是 NotFound）：$out"; exit 1 ;;
esac
# 脚本退出后 trap 删除本次集群和私有目录（含编译的二进制）
```

读回的对象应包含 `spec.node` 等于主机名、`spec.devices` 含两条记录（时间戳与 UID 随运行变化）：

```yaml
spec:
  collector: company-01
  devices:
  - driverReady: true
    kind: disk
    model: Model X
    name: sda
    present: true
    recognized: true
    serial: DISK-1
  - kind: disk
    name: sdb
    present: true
  node: company-01
```

`sda` 的硬件目录与驱动链接存在，因此 `recognized` 与 `driverReady` 为真；`sdb` 只有块节点，
所以只报告 `present`。`published` 不出现，因为本阶段没有发布者，采集器不推断该层。

对象删除与再次 NotFound 校验已在脚本内、同一私有 kubeconfig 作用域完成；脚本退出后 `trap`
删除本次集群和私有目录。若预检发现同名对象、CRD 缺失或 API 错误，脚本在采集前退出，不执行
对象删除；`trap` 只在 `created=1` 时删除本次集群，不按对象名删除任何对象。

## 运行

```bash
kos-node --kubeconfig ~/.kube/config --interval 1m
```

`--kubeconfig` 为空时使用 Pod 内的服务账号配置；`--once` 只跑一轮，`--sysfs` 指定 sysfs 挂载点。
一轮失败只记录，下一轮照常采集。

## 文档导航

| 需要 | 读 |
|---|---|
| 源码布局、测试命令、envtest 前置 | [docs/development.md](docs/development.md) |
| 镜像发布、标签与 digest | [kosd 发布页](https://github.com/tsic404/kosd/blob/main/docs/release.md) |

## 布局

包职责与测试目录见[开发页](docs/development.md#布局)。

## 构建与测试

```bash
make verify      # gofmt + go vet
make coverage    # 单测 + 生产源码语句覆盖率 ≥80%
make test        # 全部测试（需要 envtest 资产）
make acceptance  # 只跑 tests/acceptance
```

环境与用例说明见[开发页](docs/development.md#构建与测试)。
