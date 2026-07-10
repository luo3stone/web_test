# USB Video To WebRTC 思维导图

下面是从 USB 设备采集视频流，到 Web 页面通过 WebRTC 拉流播放的详细流程。

```mermaid
mindmap
  root((USB视频流到Web拉流))
    1. USB设备层
      设备接入
        USB摄像头插入主机
        Linux识别为V4L2设备
        生成设备节点
          /dev/videoX
          /dev/v4l/by-id/xxx
      设备选择
        优先使用by-id稳定路径
        避免video0漂移
      能力探测
        v4l2-ctl --list-formats-ext
        识别像素格式
          YUYV
          MJPEG
          H264
        识别分辨率
        识别FPS
      输出能力结论
        推荐模式
          h264
          mjpeg
          raw
        推荐参数
          width
          height
          fps

    2. 采集与编码层
      采集进程
        Go启动gst-launch-1.0
        单独管理子进程生命周期
          start
          stop
          restart
          startup check
      输入模式
        raw模式
          v4l2src
          video/x-raw
          videoconvert
          H264编码器
        mjpeg模式
          v4l2src
          image/jpeg
          jpegdec
          videoconvert
          H264编码器
        h264模式
          v4l2src
          video/x-h264
          h264parse
      H264编码器来源
        x264enc
          gstreamer1.0-plugins-ugly
        openh264enc
          常见于plugins-bad相关环境
        avenc_h264
          gstreamer1.0-libav
        v4l2h264enc
          某些硬编设备
      H264相关插件
        h264parse
          gstreamer1.0-plugins-bad
        rtph264pay
          gstreamer1.0-plugins-good
      输出结果
        H264 Annex-B或AVC码流
        RTP封装
        本地UDP发送
          127.0.0.1:5004

    3. Go服务层
      HTTP服务
        /
          返回播放器页面
        /api/devices
          返回设备列表
          返回能力探测结果
        /api/stream/start
          启动采集
        /api/stream/stop
          停止采集
      WebSocket信令
        /ws
        消息类型
          play
          offer
          answer
          ice-candidate
          stop
          error
          state
      播放启动流程
        浏览器发送play
        后端启动GStreamer
        启动成功后返回state
        浏览器再发送offer
      RTP桥接
        Go监听127.0.0.1:5004
        读取RTP包
        解析为pion/rtp.Packet
        写入Pion TrackLocalStaticRTP
      WebRTC会话
        创建PeerConnection
        注册H264 codec
        AddTrack
        SetRemoteDescription(offer)
        CreateAnswer
        SetLocalDescription(answer)
        交换ICE candidate
      多端关系
        单路采集
        多个浏览器可共享同一RTP源
        每个浏览器独立PeerConnection

    4. 浏览器播放层
      页面初始化
        拉取/api/devices
        展示设备能力
        自动填推荐参数
      用户操作
        选择设备
        选择模式
          auto
          raw
          mjpeg
          h264
        点击开始播放
      信令协商
        建立WebSocket
        发送play
        等待采集已启动
        创建RTCPeerConnection
        addTransceiver(video recvonly)
        createOffer
        setLocalDescription
        发送offer
        接收answer
        setRemoteDescription
        缓存并补发远端ICE
      媒体播放
        ontrack触发
        video.srcObject = MediaStream
        video.play()
        浏览器解码H264
        页面显示实时视频
      观测指标
        connectionState
        iceConnectionState
        inbound-rtp stats
          bytesReceived
          packetsReceived
          framesDecoded
          keyFramesDecoded

    5. 自动模式决策
      优先级
        h264直通优先
        mjpeg次之
        raw最后
      原因
        h264直通CPU最低
        mjpeg兼容性较强
        raw转码CPU最高
      回退策略
        探测失败时默认raw
        缺编码器时直接报错
        缺插件时直接报错

    6. 关键依赖
      Go库
        net/http
        coder/websocket
        pion/webrtc
        pion/rtp
      系统工具
        gst-launch-1.0
        gst-inspect-1.0
        v4l2-ctl
      GStreamer插件
        plugins-good
        plugins-bad
        plugins-ugly
        libav

    7. 常见故障点
      设备层
        找不到/dev/videoX
        by-id不存在
        权限不足
      采集层
        no element x264enc
        no element h264parse
        摄像头不支持所选格式
        分辨率或FPS不匹配
      RTP层
        没有first rtp packet
        RTP包格式异常
      WebRTC层
        answer未设置前收到candidate
        ICE连接失败
        PeerConnection已连通但无媒体
      浏览器层
        收到track但framesDecoded为0
        video处于waiting或stalled
        H264 profile不兼容

    8. 排障顺序
      第一步
        检查设备能力
          v4l2-ctl --list-formats-ext
      第二步
        检查GStreamer插件
          gst-inspect-1.0 x264enc
          gst-inspect-1.0 h264parse
          gst-inspect-1.0 rtph264pay
      第三步
        检查后端日志
          capture started
          first rtp packet
          rtp flow
      第四步
        检查前端日志
          收到answer
          收到远端视频轨道
          video.play()
          video stats
      第五步
        判断卡点
          无RTP
          有RTP无解码
          有解码无显示
```

## 建议阅读顺序

1. 先看 `1. USB设备层` 和 `2. 采集与编码层`
2. 再看 `3. Go服务层` 和 `4. 浏览器播放层`
3. 最后结合 `7. 常见故障点` 和 `8. 排障顺序`
