-- 0006：发证时可选的传输协议。devices.transport：
--   'auto'（默认）渲染 proto udp——OpenVPN 客户端行为，服务器 tcp4-server 时
--          UDP 握手不通自动回退 TCP；
--   'tcp'  渲染 proto tcp-client——明知 UDP 被运营商限速/丢弃的线路直接锁 TCP。
-- 选择随发证渲染进 .ovpn；换证沿用设备记录中的值（换协议需重新下载配置）。
begin;
alter table devices add column transport text not null default 'auto'
  check (transport in ('auto', 'tcp'));
commit;
