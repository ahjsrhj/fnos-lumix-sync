# fnos-lumix-sync
面向飞牛 NAS（fnOS）的原生应用，目标是在局域网内将松下 LUMIX 相机照片增量同步到 NAS。

## 当前状态

项目只使用局域网，不要求服务器具备蓝牙；以参考脚本中的 LUMIX Sync HTTP 协议为主。应用已接入 SSDP 发现、配对和实验性手动同步页面，独立同步组件已通过模拟相机测试，**尚未完成 S9 实机验证；连接监测与自动重连尚未接入**，因此不宣称支持真实相机同步。会话只保存在内存，进程重启后需要重新配对；配对后状态仅表示一次成功结果，不表示持续在线。实施范围见 `docs/plan/todo.md`。

## 构建和安装

需要 Go 1.18 或更高版本以及官方 `fnpack`（明确使用 1.2.3，其他版本未验证）。从仓库根目录运行：

```sh
go test ./...
./scripts/build-fpk.sh amd64  # x86-64
./scripts/build-fpk.sh arm64  # ARM64
```

官方 `fnpack` 二进制未发布在 Release 中，CI 通过 `scripts/install-fnpack.sh` 从固定 commit 下载并校验 SHA256；本地也可用 `FNPACK=/path/to/fnpack ./scripts/build-fpk.sh ...` 指定已有 `fnpack`。可选第二个参数指定版本，会在 FPK manifest 与二进制中同时生效，例如 `./scripts/build-fpk.sh arm64 v0.2.3`。

构建结果分别为 `dist/lumixsync-amd64.fpk` 和 `dist/lumixsync-arm64.fpk`。按 NAS 的 CPU 架构选择，在 fnOS 应用中心手动安装；启动后从桌面打开 LUMIX Sync。应用使用统一网关，声明最低 fnOS 版本 1.1.3100（国内版），实际兼容性必须在目标设备验证；ARM64 和 x86-64 目前仅完成交叉构建，不代表目标设备兼容性已通过。

本地开发可以运行 `go run ./cmd/server -listen 127.0.0.1:56680`，健康接口为 `/health`，界面为 `/`（子页面 `/connection`、`/activity`、`/settings`）。

界面为无滚动的单屏布局：顶部标签切换“总览 / 相机连接 / 同步记录”，设置放在弹窗中，底部状态条汇总当前提示。窄屏或较矮的窗口会按优先级收起相机插画、次要字段，而不是出现整页滚动；连接页卡片内部可滚动。前端按 `docs/plan/todo.md` 的约定仍是静态 HTML/CSS/少量 JavaScript，不引入独立前端服务：源码在 `internal/server/web/ui/`，Vue 3.4.38 运行时（含模板编译器）以单文件形式随二进制嵌入，许可证见 `internal/server/web/ui/VUE-LICENSE.txt`；界面只需局域网内浏览器访问，不加载任何外部资源。该开发监听地址不用于 FPK 的桌面入口；FPK 使用系统统一网关 `/app/lumixsync` 和官方规范要求的 `${TRIM_APPDEST}/app.sock`，无固定 TCP 端口。Socket 按网关要求放在应用目录中，PID、锁及日志放在 `${TRIM_PKGVAR}`；服务以包用户运行，需在 fnOS「系统设置 → 应用」中为本应用配置「可访问文件」读写权限。配对使用 SSDP 发现，不要求用户输入地址；相机必须与 NAS 网络互通，且组播不可被隔离。实验性手动同步要求先在相机上手动进入照片浏览模式，并指定应用用户可写的绝对目标目录。

## 排障与验收

- 启动失败时查看 `${TRIM_PKGVAR}/lumixsync.log`，确认安装目录、应用用户、权限及网关可用。配置保存在 `${TRIM_PKGVAR}/config.json`，同步状态由调用方指定为独立的 0600 JSON 文件；损坏时应用拒绝继续而不删除照片。若异常退出后留下 `app.sock`，启动会保守失败而不会覆盖已有 socket；确认没有其他进程使用后，由管理员清理该残留再启动。
- 在目标设备记录设备型号、CPU 架构、fnOS 版本及 FPK 版本，逐项验证安装、桌面入口、状态、重复启动、停止、重启、异常退出、系统重启和卸载。未在真实 fnOS 上验收，卸载或升级对平台应用数据的处理以实测为准；实验性同步会在目标目录创建照片文件，不覆盖已有文件。
- 包含的图标来自 `fnpack create` 默认模板，为一期占位素材。

## 持续集成与发布

- 推送 `main` 触发 `.github/workflows/ci.yml`：运行测试，交叉构建 amd64/arm64 两个 FPK（版本 `0.1.0-dev.<run>+<sha>`），作为构建产物上传，不创建 Release。
- 推送 `vX.Y.Z` 形式的 tag 触发 `.github/workflows/release.yml`：以去掉 `v` 的版本号构建并注入二进制与 manifest，在 Release 下上传 `lumixsync-<version>-amd64.fpk` 与 `lumixsync-<version>-arm64.fpk`；两种架构在同一个 job 中依次构建；Release 不存在时自动创建并生成说明，重新运行同名 tag 时会覆盖同名产物。
- 需要补发或重传时，在 Actions 中手动运行 `Release` 并填写已有 tag。
## 当前限制

- 静态协议资料没有替代 S9 真机验证；支持的机型、固件、网络拓扑和媒体字段映射尚未形成 Go/No-Go 结论。
- 手动同步页面已接入 Sync 数据源，但图库格式和状态切换尚未实机验证；手动任务不会自动切换相机模式。
- 不使用蓝牙，不调用 Lab 的 `media/transfer/notify` 或自动传输启动；定时调度器默认关闭。Sync 使用明文 HTTP，应仅在可信局域网使用。
- 目标目录、应用权限、安装升级卸载行为和统一网关鉴权仍需在授权 fnOS 设备验收。
