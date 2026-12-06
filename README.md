# 松下同步（fnos-lumix-sync）

面向飞牛 NAS（fnOS）的原生摄影同步应用（应用类别：**摄影录像**），在局域网内将松下 LUMIX 相机照片无线浏览并同步到飞牛 NAS。

回家后打开相机并连接服务，即可把新增照片同步到 NAS，无需蓝牙、读卡器或数据线。

## 功能

- **局域网无线直连**：基于 LUMIX Sync 的 HTTP / SSDP 协议，相机与 NAS 处于同一局域网即可自动发现并配对，也可手动填写相机 IP。
- **相机图库在线浏览**：自动把相机切到回放模式，浏览 SD 卡缩略图与原图预览（灯箱），按拍摄时间正序/倒序排列，支持目录导航并标记「已同步」。
- **三种同步模式**：**增量同步**（定位本地最新照片，只拉新增）、**全量同步**（补齐缺失文件）、**按需勾选同步**；可选择只同步 **JPEG** 或 **JPEG + RAW**。
- **不覆盖已有文件**：目标目录已存在的同名同尺寸文件会被跳过，不会被改写。
- **保留拍摄时间**：新落盘文件使用相机记录的拍摄时间作为修改时间，效果与 USB 直接复制一致。
- **照片删除**：在图库页删除相机上的照片，已同步的可同时删除 NAS 副本。
- **飞牛原生体验**：通过统一网关（`/app/lumixsync`）运行并复用 NAS 登录鉴权，不暴露额外端口；支持飞牛文件选择器与目录授权、跟随宿主机明暗主题、移动端适配。

## 使用

1. **安装**：按 NAS 的 CPU 架构下载对应 `.fpk`，在 fnOS 应用中心安装并启动，从桌面打开「松下同步」。
2. **授权保存目录**：点右上角「设置」，用飞牛文件选择器挑选并授权 NAS 目录（或到 fnOS「系统设置 → 应用 → 松下同步 → 文件夹授权」添加可写目录），按需选择同步格式。
3. **配对相机**：
   - 确认相机与 NAS 在同一互通的局域网，路由器未开启组播隔离（受限时在「设置」里手动填相机 IP）。
   - 在相机菜单进入「应用连接 / Wi-Fi 连接」并保持等待连接。
   - 在「相机连接」页点「启动配对」，然后在相机屏幕上确认。
4. **同步**：在「总览」页点「开始同步」，或在「相机照片」页浏览后选择增量、全量或勾选同步。进度与记录见「同步记录」页。

> **每次同步前都要重新配对。** 配对会话只保存在进程内存中，同步结束（包括取消和失败）会自动释放相机会话，服务重启后同样需要重新配对。未配对时直接点同步按钮，应用会自动发起配对并跳到连接页。

> LUMIX Sync 使用局域网明文 HTTP 协议，请仅在可信局域网环境中使用。

## 下载

从 [Releases](https://github.com/ahjsrhj/fnos-lumix-sync/releases) 按架构下载：

| 架构 | 文件 |
| --- | --- |
| x86-64（Intel / AMD） | `lumixsync-<version>-amd64.fpk` |
| ARM64 | `lumixsync-<version>-arm64.fpk` |

要求 fnOS **1.1.3100**（国内版）或更高。

## 同步行为细节

这些参数写死在代码里，不可在界面调整：

- **单路串行下载**（并发固定为 1）。实测并发 2–3 时相机媒体服务会重置连接（并发 3 失败 3/6，并发 2 失败 3/5），串行 3/3 全部成功。
- **传输期保活**：媒体读取过程中每跨一个整秒同步发一次 `getstate`，期间读取会暂停，相机同一时刻只看到一路请求；同步期间全局心跳监控静默，避免并发压垮相机。
- **失败重试**：单个文件失败后等待约 2 秒重试同一张，最多 2 次尝试；仍失败则停止整个任务，已完成的文件保留。
- **停滞中止**：媒体传输连续 30 秒没有数据会主动中止当前连接。
- **相机会话异常**：若提示相机连接被重置或长时间无响应，请给相机充电、重启相机并重新配对。

## 构建

需要 Go 1.18+ 和官方 `fnpack` 1.2.3（其他版本未验证）。

```sh
go test ./...
./scripts/install-fnpack.sh        # 下载并校验 fnpack 1.2.3
./scripts/build-fpk.sh amd64       # 产出 dist/lumixsync-amd64.fpk
./scripts/build-fpk.sh arm64       # 产出 dist/lumixsync-arm64.fpk
```

可选第二个参数指定版本，同时注入 FPK manifest 与二进制：`./scripts/build-fpk.sh amd64 v0.8.5`。已有 `fnpack` 时用 `FNPACK=/path/to/fnpack` 指定。

本地开发：`go run ./cmd/server -listen 127.0.0.1:56680`，健康检查 `/health`，界面 `/`（子页面 `/gallery`、`/connection`、`/activity`、`/settings`、`/logs`）。

前端源码在 `internal/server/web/ui/`，Vue 3.4.38 运行时（含模板编译器）以单文件嵌入二进制，界面不加载任何外部资源。FPK 使用系统统一网关 `/app/lumixsync` 和 `${TRIM_APPDEST}/app.sock`，无固定 TCP 端口；PID、锁、配置和日志放在 `${TRIM_PKGVAR}`。

## 排障

- 启动失败看 `${TRIM_PKGVAR}/lumixsync.log`，确认安装目录、应用用户、权限和网关可用。
- 配置在 `${TRIM_PKGVAR}/config.json`，同步状态在独立 JSON 文件中。状态损坏时应用会保守拒绝继续，不会覆盖或删除照片。
- 无法写入目标目录时，在「设置」里重新选择目录授权，或到 fnOS 文件夹授权里确认读写权限。
- 「详细日志」页提供连接与同步的逐步诊断记录（已脱敏 session token）。

## 持续集成与发布

- 推送 `main` 触发 `.github/workflows/ci.yml`：跑测试，交叉构建 amd64/arm64 FPK（版本 `0.1.0-dev.<run>+<sha>`）作为构建产物，不创建 Release。
- 推送 `vX.Y.Z` tag 触发 `.github/workflows/release.yml`：以去掉 `v` 的版本号构建并注入二进制与 manifest，上传 `lumixsync-<version>-amd64.fpk` 与 `lumixsync-<version>-arm64.fpk`；Release 不存在时自动创建，重跑同名 tag 会覆盖产物。
- 补发时在 Actions 手动运行 `Release` 并填写已有 tag。

## 目录结构

```
cmd/server/          入口
internal/lumixsync/  相机协议：SSDP 发现、配对、cam.cgi、DLNA 图库、媒体下载
internal/syncengine/ 同步引擎：去重、增量判定、原子写入、失败重试
internal/syncsource/ 相机图库到同步引擎的数据源适配
internal/server/     HTTP API、任务调度、内嵌 Web UI
packaging/fnos/      FPK 打包清单与回调脚本
references/          逆向参考材料（官方 APK 与分析文档，仅供研究）
```

## 许可证

本项目以 [MIT 许可证](LICENSE) 发布。

第三方组件保留各自许可证：内嵌的 Vue 运行时见 `internal/server/web/ui/VUE-LICENSE.txt`。

`references/` 下的官方 APK 与反编译分析文档仅用于协议研究，不属于本项目代码。
