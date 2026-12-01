# 松下同步（fnos-lumix-sync）

面向飞牛 NAS（fnOS）的原生摄影同步应用（应用类别：**摄影录像**），支持在局域网内将松下 LUMIX 相机照片无线浏览并增量同步到飞牛 NAS。

## 应用介绍与功能亮点

- **免蓝牙、免读卡器局域网无线直连**：基于 LUMIX Sync HTTP / SSDP 协议，相机与飞牛 NAS 处于同一局域网即可自动发现并完成配对，也支持手动填写相机 IP 直连探测。
- **相机图库实时浏览与筛选**：支持自动将相机切换至回放模式，在线浏览相机 SD 卡缩略图、原图预览（灯箱查看）、按拍摄时间倒序/正序排列及目录导航，并直观标记“已同步”状态。
- **多种安全同步模式**：支持**按需勾选同步**、**增量同步**（自动定位本地最新照片，仅拉取之后的新增照片）和**全量同步**（对比本地目录补齐缺失照片）；支持仅同步 **JPEG** 或 **JPEG + RAW**，可调并发下载路数，默认不覆盖目标目录已有文件。
- **深度集成飞牛 fnOS 体验**：通过飞牛统一网关（`/app/lumixsync`）运行，复用 NAS 登录鉴权，无需暴露额外端口；支持飞牛原生文件选择器与文件夹授权、跟随宿主机明暗主题、窗口标题同步及移动端适配界面。

## 使用说明

1. **安装并启动应用**：根据飞牛 NAS 的 CPU 架构选择对应 `.fpk` 安装包，在 fnOS 应用中心安装并启动，随后从桌面打开「松下同步」。
2. **授权并选择保存目录**：点击右上角「设置」，通过飞牛文件选择器挑选并自动授权 NAS 保存目录（或前往 fnOS「系统设置 → 应用 → 松下同步 → 文件夹授权」添加可写目录），按需设置同步格式（`JPEG` 或 `JPEG + RAW`）和并发数（局域网建议 1–2 路）。
3. **连接并配对相机**：
   - 确保松下相机与飞牛 NAS 处于同一互通的局域网，且路由器未开启组播隔离（若组播受限，可在「设置」中手动填写相机 IP）。
   - 在相机菜单中进入「应用连接 / Wi-Fi 连接」并保持等待连接状态。
   - 在应用的「相机连接」页面点击「启动配对」，随后在相机屏幕上确认连接。
4. **浏览与同步照片**：
   - 配对成功后，可在「总览」页点击「立即同步」，或在「相机照片」页浏览缩略图后选择**增量同步**、**全量同步**或勾选指定照片同步。
   - 同步进度与脱敏记录可在「同步记录」页实时查看；已同步文件可直接从「打开目录」跳转至飞牛文件管理查看。

> 提示：配对会话保存在进程内存中，服务重启后需重新配对；LUMIX Sync 使用局域网明文 HTTP 协议，请仅在可信局域网环境中使用。

## 构建和安装

需要 Go 1.18 或更高版本以及官方 `fnpack`（明确使用 1.2.3，其他版本未验证）。从仓库根目录运行：

```sh
go test ./...
./scripts/build-fpk.sh amd64  # x86-64
./scripts/build-fpk.sh arm64  # ARM64
```

官方 `fnpack` 二进制未发布在 Release 中，CI 通过 `scripts/install-fnpack.sh` 从固定 commit 下载并校验 SHA256；本地也可用 `FNPACK=/path/to/fnpack ./scripts/build-fpk.sh ...` 指定已有 `fnpack`。可选第二个参数指定版本，会在 FPK manifest 与二进制中同时生效，例如 `./scripts/build-fpk.sh arm64 v0.2.3`。

构建结果分别为 `dist/lumixsync-amd64.fpk` 和 `dist/lumixsync-arm64.fpk`。按 NAS 的 CPU 架构选择，在 fnOS 应用中心手动安装；启动后从桌面打开「松下同步」。应用使用统一网关，声明最低 fnOS 版本 1.1.3100（国内版）。

本地开发可以运行 `go run ./cmd/server -listen 127.0.0.1:56680`，健康接口为 `/health`，界面为 `/`（子页面 `/gallery`、`/connection`、`/activity`、`/settings`）。

前端源码位于 `internal/server/web/ui/`，Vue 3.4.38 运行时（含模板编译器）以单文件形式随二进制嵌入，许可证见 `internal/server/web/ui/VUE-LICENSE.txt`；界面不加载任何外部资源。FPK 使用系统统一网关 `/app/lumixsync` 和官方规范要求的 `${TRIM_APPDEST}/app.sock`，无固定 TCP 端口；PID、锁、配置及日志放在 `${TRIM_PKGVAR}`。

## 排障与注意事项

- 启动失败时查看 `${TRIM_PKGVAR}/lumixsync.log`，确认安装目录、应用用户、权限及网关可用。配置保存在 `${TRIM_PKGVAR}/config.json`，同步状态保存在独立 JSON 文件中，损坏时应用会保守拒绝继续而不会覆盖或删除照片。
- 若发现无法写入目标目录，请在应用「设置」中重新选择目录授权，或在 fnOS「系统设置 → 应用 → 松下同步 → 文件夹授权」中确认具备读写权限。
- 图标遵循飞牛官方图标规范（`packaging/fnos/ICON.PNG` 64×64、`packaging/fnos/ICON_256.PNG` 256×256，以及 `packaging/fnos/app/ui/images/icon_{64,256}.png`）。

## 持续集成与发布

- 推送 `main` 触发 `.github/workflows/ci.yml`：运行测试，交叉构建 amd64/arm64 两个 FPK（版本 `0.1.0-dev.<run>+<sha>`），作为构建产物上传，不创建 Release。
- 推送 `vX.Y.Z` 形式的 tag 触发 `.github/workflows/release.yml`：以去掉 `v` 的版本号构建并注入二进制与 manifest，在 Release 下上传 `lumixsync-<version>-amd64.fpk` 与 `lumixsync-<version>-arm64.fpk`；两种架构在同一个 job 中依次构建；Release 不存在时自动创建并生成说明，重新运行同名 tag 时会覆盖同名产物。
- 需要补发或重传时，在 Actions 中手动运行 `Release` 并填写已有 tag。
