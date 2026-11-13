# LUMIX S9 AutoSave NAS

来源：[Notion 页面](https://app.notion.com/p/hexer/LUMIX-S9-AutoSave-NAS-3c3f1b946d7180879d90c49bad815773?source=copy_link)

> 目标：实现类似 FujiAutoSave 的体验------外出使用 Panasonic LUMIX S9<br>拍摄，回家后相机连接家庭网络，由 NAS 自动发现相机并仅同步 SD<br>卡中的新增照片/RAW/视频。
## 1. 项目目标
期望最终工作流：
```plain text
外出拍摄
   ↓
LUMIX S9 / SD Card
   ↓ 回家、相机开机
家庭 Wi-Fi
   ├── LUMIX S9
   └── NAS（飞牛 / 群晖 / TrueNAS / Linux）
            ↓
       lumix-autosave
            ↓
     枚举相机 SD 卡
            ↓
     与已同步记录比较
        ├── 已存在 → Skip
        └── 新文件 → Download
            ↓
       NAS 照片目录
```
核心要求：
- 不要求拍摄时实时上传。
- 不希望每次手动选择照片。
- 回家后尽可能自动完成同步。
- 增量同步，只下载尚未备份的文件。
- 优先支持 JPEG + RW2 RAW。
- 后续可考虑 MP4/MOV。
- 服务应能运行在 Linux / Docker / NAS。
- 最理想状态是相机开机并连上家庭 Wi-Fi 后无需人工操作。
---
## 2. 与 FujiAutoSave 的区别
参考项目：
- FujiAutoSave: [https://github.com/Varorbc/FujiAutoSave](https://github.com/Varorbc/FujiAutoSave)
FujiAutoSave 利用了 Fujifilm 的 PC AutoSave 工作流。
LUMIX S9 没有发现完全等价、成熟且专门面向 NAS/Docker 的开源 AutoSave<br>项目。
因此 LUMIX 方案更可能采用：
```plain text
NAS 主动访问相机
        ↓
Panasonic Wi-Fi HTTP API
        ↓
UPnP ContentDirectory
        ↓
枚举 SD 卡
        ↓
HTTP 下载文件
```
而不是等待相机主动把新增文件 Push 到 NAS。
---
## 3. 已发现的关键项目
### 3.1 liblumix
GitHub：
[https://github.com/njfdev/liblumix](https://github.com/njfdev/liblumix)
这是目前最值得参考的项目之一。
项目对 LUMIX Wi-Fi API / LUMIX Sync 通信进行了逆向。
已知能力包括：
- Linux 环境运行。
- 连接 LUMIX 相机。
- Wi-Fi API 通信。
- 相机控制。
- JPEG 下载。
- RAW 下载。
- 作者使用过 S5IIX 等较新的 LUMIX 机型进行测试。
S5IIX 与 S9 属于相对接近的一代 LUMIX 平台，因此参考价值较高。
用途：
- 研究认证/握手。
- 研究新版 LUMIX API。
- 参考 RAW/JPEG 下载实现。
- 如果协议兼容，可直接复用部分代码。
---
### 3.2 libgphoto2 LUMIX Driver
GitHub：
[https://github.com/gphoto/libgphoto2](https://github.com/gphoto/libgphoto2)
LUMIX 驱动源码：
[https://github.com/gphoto/libgphoto2/blob/master/camlibs/lumix/lumix.c](https://github.com/gphoto/libgphoto2/blob/master/camlibs/lumix/lumix.c)
这是另一个非常重要的参考实现。
代码中已经包含 Panasonic/LUMIX 网络协议相关逻辑，例如：
```plain text
http://CAMERA_IP/cam.cgi?mode=getstate
http://CAMERA_IP/cam.cgi?mode=camcmd&value=playmode
http://CAMERA_IP/cam.cgi?mode=get_content_info
```
其中 `get_content_info` 可用于获取相机存储内容相关信息。
此外相机可能在：
```plain text
http://CAMERA_IP:60606/Server0/CDS_control
```
暴露 UPnP ContentDirectory 服务。
通过 SOAP `Browse` 请求可以枚举相机 SD 卡中的媒体。
这是实现 AutoSave 最重要的基础之一。
---
## 4. Panasonic Wi-Fi API 初步结构
预计通信结构：
```plain text
LUMIX S9
   │
   ├── HTTP / cam.cgi
   │      ├── getstate
   │      ├── camcmd
   │      └── get_content_info
   │
   └── UPnP / SOAP :60606
          ↓
     ContentDirectory
          ↓
        Browse
          ↓
   SD 卡媒体列表
          ↓
      HTTP GET
          ↓
         NAS
```
可能的 API：
```plain text
GET /cam.cgi?mode=getstate
GET /cam.cgi?mode=camcmd&value=playmode
GET /cam.cgi?mode=get_content_info
```
UPnP：
```plain text
POST http://CAMERA_IP:60606/Server0/CDS_control
```
SOAP Action 重点研究：
```plain text
Browse
```
---
## 5. 第一版程序架构
建议项目名称暂定：
```plain text
lumix-autosave
```
目录结构可以设计为：
```plain text
lumix-autosave/
├── discovery/
│   └── 相机发现
│
├── lumix/
│   ├── handshake
│   ├── getstate
│   ├── playmode
│   ├── content_info
│   └── content_directory
│
├── sync/
│   ├── scanner
│   ├── comparator
│   └── downloader
│
├── storage/
│   └── sqlite
│
├── docker/
│   └── Dockerfile
│
└── main
```
第一版建议 Python 或 Go。
如果只是验证协议，Python 开发速度最快。
如果后续长期作为 NAS daemon 运行，可以再考虑 Go。
---
## 6. 增量同步设计
不能只依赖文件名判断。
建议 SQLite 保存：
```plain text
camera_id
object_id
filename
filesize
capture_time
media_type
remote_url
local_path
downloaded_at
status
```
基本流程：
```plain text
发现 S9
   ↓
连接 API
   ↓
切换 Play Mode
   ↓
Browse SD Card
   ↓
获得所有媒体对象
   ↓
查询 SQLite
   ↓
┌───────────────────────┐
│ 已同步？               │
├───────────┬───────────┤
│ YES       │ NO        │
│ Skip      │ Download  │
└───────────┴───────────┘
                 ↓
           下载临时文件
                 ↓
          校验大小/完整性
                 ↓
              rename
                 ↓
          写入 SQLite
```
下载时建议：
```plain text
P1000123.RW2.part
```
下载成功后再 rename：
```plain text
P1000123.RW2
```
避免网络中断留下看似完整的损坏文件。
---
## 7. NAS 目录建议
例如：
```plain text
/photos/LUMIX/S9/
├── 2026/
│   ├── 2026-08-21/
│   │   ├── P1000123.JPG
│   │   ├── P1000123.RW2
│   │   ├── P1000124.JPG
│   │   └── P1000124.RW2
│   └── ...
└── ...
```
也可以第一版保持 SD 卡原目录结构：
```plain text
/photos/LUMIX/S9/DCIM/100_PANA/
```
推荐第一版不要修改文件名。
---
## 8. Docker 设计
最终目标：
```yaml
services:
  lumix-autosave:
    image: lumix-autosave
    network_mode: host
    volumes:
      - /vol1/photos/LUMIX:/photos
      - /vol1/docker/lumix-autosave:/data
    environment:
      - TZ=Asia/Shanghai
```
可能需要 `network_mode: host`，因为：
- SSDP/UPnP discovery 依赖 multicast。
- Docker bridge 网络可能影响局域网设备发现。
- NAS 需要直接访问 S9 的局域网 IP。
SQLite：
```plain text
/data/lumix-autosave.db
```
照片：
```plain text
/photos/S9/
```
---
## 9. 最大未知点：网络连接方式
照片枚举和下载并不是目前最大的技术风险。
最大的未知点是：
> S9 是否可以在无需手机参与的情况下加入家庭 Wi-Fi，并保持可供 NAS 访问的<br>HTTP API。
理想情况：
```plain text
家庭 Wi-Fi
      │
 ┌────┴─────┐
 │          │
S9         NAS
 │          │
 └── HTTP ──┘
```
如果成立：
```plain text
S9 开机
  ↓
自动加入家庭 Wi-Fi
  ↓
NAS 发现 S9
  ↓
AutoSave
```
项目基本可行。
如果必须由 LUMIX Lab / LUMIX Sync 通过 Bluetooth 触发<br>Wi-Fi，则需要继续研究：
- Bluetooth 握手协议。
- Wi-Fi 启动命令。
- 是否能模拟手机。
- 是否存在无需 Bluetooth 的 PC/LAN 模式。
---
## 10. S9 / LUMIX Lab 的 Bluetooth 问题
S9 官方主要配套 LUMIX Lab。
其自动传输工作流可能包含：
```plain text
S9
 ↓ Bluetooth
LUMIX Lab
 ↓
触发 Wi-Fi
 ↓
高速传输
```
因此"完全无人值守"的难点可能不是 HTTP 下载，而是：
```plain text
如何让 S9 自动进入 NAS 可访问的 Wi-Fi 状态？
```
这是施工前最需要实机确认的问题。
---
## 11. 第一阶段：实机验证
在正式写项目之前，先验证 S9 是否开放兼容的 HTTP API。
### Test 1：获得 S9 IP
让 S9 和 Mac/PC 处于同一局域网。
从以下位置寻找 IP：
- 路由器 DHCP Client List。
- ARP 表。
- mDNS。
- SSDP。
- 局域网扫描。
假设：
```plain text
S9_IP=192.168.1.123
```
### Test 2：测试 cam.cgi
执行：
```bash
curl "<http://192.168.1.123/cam.cgi?mode=getstate>"
```
期待类似：
```xml
<camrply>
    <result>ok</result>
    ...
</camrply>
```
如果成功：
**这是整个项目最关键的 Positive Signal。**
### Test 3：测试 Content Info
```bash
curl "<http://192.168.1.123/cam.cgi?mode=get_content_info>"
```
观察是否返回 SD 卡内容信息。
### Test 4：测试 60606
```bash
curl -v "<http://192.168.1.123:60606/>"
```
确认 UPnP 服务是否存在。
之后继续研究：
```plain text
/Server0/CDS_control
```
### Test 5：SOAP Browse
构造 ContentDirectory `Browse` SOAP 请求。
目标：
```plain text
列出 SD 卡中的：
- JPEG
- RW2
- MP4
- MOV
```
### Test 6：下载一个文件
从 Browse 返回的 URL：
```bash
curl -o test.RW2 "http://S9_IP/..."
```
如果 RAW 可以完整下载，则核心技术验证完成。
---
## 12. 第二阶段：最小可行产品 MVP
第一版不要做 UI。
目标只有：
```bash
lumix-autosave --camera 192.168.1.123 --output /photos/S9
```
程序：
1. 连接 S9。
2. 完成必要 handshake。
3. 进入 Playback Mode。
4. Browse SD 卡。
5. 打印文件列表。
6. 对比 SQLite。
7. 下载不存在的文件。
8. 保存同步记录。
9. 退出。
成功标准：
```plain text
第一次：
SD Card = 500 files
NAS = 0
→ Download 500

第二次：
SD Card = 500
NAS = 500
→ Download 0

出去拍摄：

SD Card = 537
NAS = 500
→ Download 37
```
这就是 AutoSave 的核心。
---
## 13. 第三阶段：自动发现
MVP 成功后再做 discovery。
优先研究：
### SSDP
搜索 Panasonic UPnP device。
### mDNS
检查 S9 是否广播 hostname/service。
### ARP / subnet scan
最后兜底：
```plain text
192.168.1.0/24
```
并对每个 IP：
```plain text
/cam.cgi?mode=getstate
```
做低频探测。
也可以允许配置固定 IP：
```yaml
camera:
  ip: 192.168.1.123
```
建议给路由器设置 DHCP Reservation。
---
## 14. 第四阶段：Daemon
Docker 常驻：
```plain text
while true:
    discover_camera()

    if camera_found:
        sync()

    sleep(30)
```
需要处理：
- 相机突然关机。
- Wi-Fi 中断。
- SD 卡拔出。
- RAW 下载一半断线。
- NAS 空间不足。
- 同名文件。
- 相机重新格式化 SD 卡。
- 文件计数回退。
- 多张 SD 卡。
- 多台 LUMIX。
---
## 15. 不建议第一版实现的东西
先不要做：
- Web UI。
- 手机 App。
- 相册管理。
- AI 分类。
- 自动删除相机照片。
- EXIF 数据库。
- RAW 转 JPEG。
- 视频转码。
- 多用户。
- 云同步。
第一版唯一目标：
> S9 开机 → NAS 自动发现 → 新文件安全下载。
---
## 16. 安全原则
AutoSave **只读相机**。
第一版禁止：
```plain text
DELETE
FORMAT
MOVE
```
只允许：
```plain text
LIST
GET
```
不要实现"同步完成自动删除 SD 卡照片"。
即使以后实现，也必须默认关闭并明确二次确认。
---
## 17. 重点参考资料
### FujiAutoSave
[https://github.com/Varorbc/FujiAutoSave](https://github.com/Varorbc/FujiAutoSave)
用于参考：
- NAS AutoSave 产品形态。
- Docker 化。
- 自动发现。
- 增量同步体验。
### liblumix
[https://github.com/njfdev/liblumix](https://github.com/njfdev/liblumix)
重点研究：
- 新版 LUMIX Wi-Fi API。
- handshake。
- S5IIX。
- RAW/JPEG 下载。
- Linux 实现。
### libgphoto2
[https://github.com/gphoto/libgphoto2](https://github.com/gphoto/libgphoto2)
LUMIX Driver：
[https://github.com/gphoto/libgphoto2/blob/master/camlibs/lumix/lumix.c](https://github.com/gphoto/libgphoto2/blob/master/camlibs/lumix/lumix.c)
重点研究：
- `cam.cgi`
- `getstate`
- `playmode`
- `get_content_info`
- UPnP
- ContentDirectory
- SOAP Browse
- 文件下载
### Panasonic S9 官方说明
S9 网络/PC 发送等功能可以从 Panasonic DC-S9 在线说明书继续确认：
[https://eww.pavc.panasonic.co.jp/dscoi/DC-S9/index.html](https://eww.pavc.panasonic.co.jp/dscoi/DC-S9/index.html)
---
## 18. 当前可行性判断
模块                    判断
---
Linux / Docker          🟢<br>Panasonic HTTP API      🟢 已有逆向实现<br>获取 SD 卡内容          🟢 已有参考实现<br>UPnP ContentDirectory   🟢<br>JPEG 下载               🟢<br>RW2 下载                🟢 有现有项目支持<br>增量同步                🟢 自行实现简单<br>SQLite 状态记录         🟢<br>NAS 保存                🟢<br>自动发现 S9             🟡 需要实机验证<br>S9 加入家庭 LAN         🟡 重点验证<br>无手机参与              🟡<br>开机完全自动同步        🟡 取决于网络连接机制
---
## 19. 施工优先级
按这个顺序推进：
```plain text
P0
│
├── S9 与电脑进入同一 LAN
│
├── curl getstate
│
├── 验证 handshake
│
├── get_content_info
│
├── SOAP Browse
│
└── 下载一个 RW2
      ↓
P1
│
├── Python CLI
├── 文件枚举
├── SQLite
└── 增量下载
      ↓
P2
│
├── Docker
├── NAS Volume
├── 自动发现
└── daemon
      ↓
P3
│
├── S9 自动入网
├── 无手机工作流
├── 重试/断点
└── 完整 AutoSave
```
---
## 20. 最关键的 Go / No-Go 测试
施工前不要先写大量代码。
第一件事：
```bash
curl "http://S9_IP/cam.cgi?mode=getstate"
```
然后确认：
```plain text
S9 与 NAS 可以同时处于家庭 LAN
             +
NAS 能直接访问 S9 HTTP API
             +
可以 Browse SD 卡
             +
可以 GET 一个完整 RW2
```
如果这四项全部成立：
> **Lumix S9 AutoSave → NAS 的核心方案成立。**
剩余工作主要是工程化，而不是协议可行性问题。
如果 S9 无法在普通家庭 LAN 下暴露 API，则下一阶段研究重点切换为：
> **LUMIX Lab / LUMIX Sync 的 Bluetooth → Wi-Fi 建链流程逆向。**
---
## 21. 项目最终定义
一句话：
> **LumixAutoSave 是一个运行在 NAS/Linux/Docker 上的服务，在 LUMIX S9<br>回到家庭网络后自动发现相机，通过 Panasonic Wi-Fi HTTP + UPnP<br>ContentDirectory API 枚举 SD 卡，并将尚未备份的<br>JPEG/RW2/视频增量下载到 NAS。**
第一里程碑不是"写出 AutoSave"，而是：
> **成功从同一 LAN 中通过 curl/HTTP API 从 S9 下载一个 RW2。**
完成这个验证后，再正式进入项目施工。
