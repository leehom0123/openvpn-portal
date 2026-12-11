#!/bin/sh
# 内网 DNS 自动记录钩子：stdin 收 JSON，这里追加到文件充当登记簿。
# 生产落地时替换为 nsupdate / 权威 DNS API 调用。
# E2E 故障注入：存在 /pki/legacy/dns-fail 标记文件时模拟登记失败（退出码非 0）。
if [ -f /pki/legacy/dns-fail ]; then
  cat >/dev/null
  echo "dns-hook: injected failure" >&2
  exit 1
fi
# payload 无尾换行，逐条补一行保证登记簿一行一条记录（断言按行计数）
cat >> /status/dns-records.jsonl
echo >> /status/dns-records.jsonl
