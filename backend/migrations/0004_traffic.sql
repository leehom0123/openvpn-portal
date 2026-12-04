-- 流量统计：按设备×分钟保存 OpenVPN 状态快照差值增量。方向为客户端视角：
-- rx=下行（status 的 Bytes Sent，服务端发出）、tx=上行（Bytes Received，服务端收到）。
-- 周期聚合（今日/本周/本月）由查询侧按设置时区（空=服务器系统时区）边界过滤，本表只存增量。
create table device_traffic (
  device_id uuid not null references devices(id) on delete cascade,
  minute    timestamptz not null,
  rx        bigint not null default 0,
  tx        bigint not null default 0,
  primary key (device_id, minute)
);
create index device_traffic_minute_idx on device_traffic (minute);
