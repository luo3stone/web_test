# web_test

USB 摄像头转 WebRTC 的最小 Go 服务骨架。

## 架构

链路如下：

`USB camera -> V4L2 -> GStreamer -> RTP(UDP/127.0.0.1:5004) -> Go/Pion -> WebRTC -> Browser`

职责拆分：

- Go：HTTP 服务、WebSocket 信令、WebRTC PeerConnection、RTP 分发
- GStreamer：USB 摄像头采集、转码或 H.264 直通、RTP 封装
- 浏览器：WebRTC 协商和视频播放

## 目录

- `cmd/server/main.go`：服务入口
- `internal/capture`：GStreamer 采集进程管理
- `internal/device`：视频设备枚举
- `internal/webrtcsvc`：WebSocket 信令和 Pion WebRTC
- `internal/server`：HTTP 路由和嵌入式页面

## 运行要求

- Linux，带 V4L2 设备节点
- 已安装 `gst-launch-1.0`
- Go 1.24+

## 启动

```bash
go run ./cmd/server
```

默认监听：

- HTTP：`http://127.0.0.1:8080`
- RTP 输入：`127.0.0.1:5004`

可选环境变量：

- `HTTP_ADDR=:8080`
- `STUN_SERVERS=stun:stun.l.google.com:19302`
- `WS_ORIGIN_PATTERNS=http://192.168.110.194:80,http://your-frontend-host`
- `WS_ALLOW_ALL_ORIGINS=true`

说明：

- 默认情况下，如果没有配置 `WS_ORIGIN_PATTERNS`，服务会放开跨域 WebSocket，方便从其他前端页面直接连接 `ws://<server>:8080/ws`。
- 如果播放器页面不是从该服务自己的 `http://<server>:8080/` 打开，而是从其他 Web 页面跨域连接 `ws://<server>:8080/ws`，需要配置 `WS_ORIGIN_PATTERNS` 或在联调环境下直接设置 `WS_ALLOW_ALL_ORIGINS=true`。
- `WS_ALLOW_ALL_ORIGINS=true` 会关闭 WebSocket Origin 校验，只建议在局域网联调阶段使用。

## 页面操作

打开 `/` 后：

1. 刷新设备列表
2. 选择 USB 设备或手工填写 `/dev/v4l/by-id/...`
3. 选择输入格式模式
4. 点击“开始播放”

支持的输入模式：

- `auto`：自动探测设备能力，优先 `h264 -> mjpeg -> raw`
- `raw`：适合 `YUYV` 等原始格式，后端转 H.264
- `mjpeg`：适合 MJPEG 摄像头，后端解码后再转 H.264
- `h264`：适合摄像头原生输出 H.264，直接 RTP 封装

## HTTP / WebSocket 接口

- `GET /`：播放器页面
- `GET /api/devices`：枚举可用视频设备，并返回能力探测结果
- `POST /api/stream/start`：启动采集
- `POST /api/stream/stop`：停止采集
- `GET /ws`：WebSocket 信令通道

WebSocket 消息示例：

```json
{ "type": "play", "device": "/dev/v4l/by-id/xxx", "mode": "auto", "width": 1280, "height": 720, "fps": 30, "bitrateKbps": 2500 }
{ "type": "offer", "sdp": "base64(...)" }
{ "type": "answer", "sdp": "base64(...)" }
{ "type": "ice-candidate", "candidate": { "...": "..." } }
{ "type": "stop" }
```

说明：

- `offer.sdp` 和 `answer.sdp` 现在默认使用 Base64 传输，避免明文 SDP 中的换行在 JSON / WebSocket 链路里触发兼容问题。
- 服务端对收到的 `offer.sdp` 做“明文 SDP / Base64 SDP”双兼容解析。

## 当前范围

当前实现是首版骨架，特点如下：

- 单路视频
- 无音频
- 单页面播放
- 首版按局域网优先
- 已支持设备能力探测与 `auto` 模式选路

## 下一步建议

- 增加多客户端会话治理
- 增加公网访问所需的 TURN
- 增加更稳的 GStreamer 健康检查与自动重启
