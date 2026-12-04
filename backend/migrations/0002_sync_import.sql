-- 0002 第二阶段：外部 CRL 导入来源标记 + CCD/DNS 可重试同步任务
alter table cert_serials add column source text not null default 'portal'
  check (source in ('portal','imported'));
alter table cert_serials add column imported_at timestamptz;
-- 吊销时快照通用名：设备记录删除后回滚导出仍可还原 DN
alter table cert_serials add column cn text;
-- 导入条目可能拿不到到期时间（无 index.txt），NULL 表示永久保留
alter table cert_serials alter column not_after drop not null;

create table sync_jobs (
  id bigint generated always as identity primary key,
  kind text not null check (kind in ('ccd','dns')),
  op text not null check (op in ('add','remove')),
  device_id uuid references devices(id) on delete set null,
  cn text not null,
  label text not null default '',
  vpn_ip text not null default '',
  state text not null default 'pending' check (state in ('pending','done','error')),
  attempts int not null default 0,
  last_error text not null default '',
  next_try timestamptz not null default now(),
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now()
);
-- 同一 CN 同类别只留一条未完成任务（入队时旧任务被置 done）
create index sync_jobs_open on sync_jobs (kind, cn) where state <> 'done';
