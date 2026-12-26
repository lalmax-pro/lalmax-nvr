# 从 HA 手机通知回放入侵告警

1. 按[集成指南](home-assistant.md)把摄像头对应的流发布到 HA。在 NVR 启用该流的录像计划。要查看事发前的画面，录像需要覆盖事发前的时段。
2. 按 [AI 配置指南](ai-setup-guide.md)启用带 JPEG 的入侵告警。在 HA **开发者工具 → 事件** 中监听 `lalmax_nvr_event`，确认 `ai_intrusion` 事件包含 `snapshot_url` 和 `playback_url`。如果缺少这两个字段，请同时更新 NVR 和 HA 集成。
3. 在 HA 新建自动化，切换到 YAML 编辑器。把示例中的 `door`、`notify.mobile_app_my_phone` 和 `https://ha.example.com` 换成实际流 ID、手机通知动作和手机可访问的 HA 地址。地址末尾不要加斜杠。接入多台 NVR 时，在 `event_data` 中再指定 `instance_id`。
4. 保存自动化。触发人员入侵告警后，检查手机通知中的截图。点按通知可打开录像。

```yaml
alias: 门口人员入侵通知
triggers:
  - trigger: event
    event_type: lalmax_nvr_event
    event_data:
      type: ai_intrusion
      stream_id: door
conditions:
  - condition: template
    value_template: >-
      {{ 'person' in trigger.event.data.labels
         and trigger.event.data.snapshot_url is defined
         and trigger.event.data.playback_url is defined }}
actions:
  - action: notify.mobile_app_my_phone
    data:
      title: 门口检测到人员
      message: 点按查看录像
      data:
        image: "{{ trigger.event.data.snapshot_url }}"
        url: "https://ha.example.com{{ trigger.event.data.playback_url }}"
        clickAction: "https://ha.example.com{{ trigger.event.data.playback_url }}"
mode: queued
```

`snapshot_url` 只在 NVR 保存了事件 JPEG 时出现。普通 `ai_detection` 检测可以只发回放链接。将触发类型改成 `ai_detection`，移除截图条件和 `image` 字段即可。

打开 `playback_url` 时，NVR 查找覆盖事发时间的已完成 MP4。录像仍在写入时会返回 404，待分段写完后可再点一次。播放器支持 `#t=` 时，回放从事件前 10 秒开始。当前分段的前置画面不足 10 秒时，从该段开头播放。没有对应录像时，链接不会跳转到其他时段。

链接由 HA 签名，有效期为 1 小时。拿到链接的人在有效期内可以访问对应媒体。避免公开分享通知、事件内容或自动化跟踪记录。撤销流发布后，NVR 会拒绝后续读取。
