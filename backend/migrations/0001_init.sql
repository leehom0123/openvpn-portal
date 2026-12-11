-- 0001 初始结构
-- gen_random_uuid() 为 PG13+ 内置，不额外依赖 pgcrypto（宝塔 PG 的该扩展加载会失败）

create table groups (
  id uuid primary key default gen_random_uuid(),
  name text not null unique check (name ~ '^[a-z0-9][a-z0-9_-]{1,40}$'),
  comment text not null default '',
  quota int not null default 3 check (quota between 1 and 100),
  visibility text not null default 'user' check (visibility in ('user','group','everyone')),
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now()
);

create table users (
  id uuid primary key default gen_random_uuid(),
  sub text not null unique check (sub ~ '^[A-Za-z0-9._-]{2,64}$'),
  name text not null default '',
  email text not null default '',
  role text not null default 'user' check (role in ('user','admin')),
  group_id uuid not null references groups(id),
  disabled boolean not null default false,
  last_login_at timestamptz,
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now()
);

create table devices (
  id uuid primary key default gen_random_uuid(),
  user_id uuid not null references users(id),
  name text not null check (btrim(name) <> '' and length(name) <= 64),
  label text not null unique check (label ~ '^[a-z0-9]([a-z0-9-]{0,24}[a-z0-9])?$' and label not like '%--%'),
  cn text not null unique,
  vpn_ip inet not null unique,
  cert_serial text not null,
  cert_fingerprint text not null,
  cert_not_before timestamptz not null,
  cert_not_after timestamptz not null,
  status text not null default 'active' check (status in ('active','revoked','expired')),
  revoked_at timestamptz,
  revoke_reason text not null default '',
  note text not null default '',
  config text not null default '',
  issued_at timestamptz not null default now(),
  renewed_at timestamptz,
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now()
);
create index devices_user_idx on devices(user_id);

-- 证书序列历史：换证/吊销后旧序列进 CRL 的依据
create table cert_serials (
  serial text primary key,
  device_id uuid references devices(id) on delete set null,
  fingerprint text not null,
  not_before timestamptz not null,
  not_after timestamptz not null,
  issued_at timestamptz not null default now(),
  revoked_at timestamptz,
  revoke_reason text not null default '',
  superseded_at timestamptz
);
create index cert_serials_device_idx on cert_serials(device_id);

create table download_tokens (
  token_hash text primary key,
  device_id uuid not null references devices(id) on delete cascade,
  created_by uuid not null references users(id),
  config text not null,
  expires_at timestamptz not null,
  used_at timestamptz
);

create table sessions (
  token_hash text primary key,
  user_id uuid not null references users(id) on delete cascade,
  created_at timestamptz not null default now(),
  expires_at timestamptz not null,
  last_seen_at timestamptz not null default now()
);

create table audit_logs (
  id bigint generated always as identity primary key,
  ts timestamptz not null default now(),
  actor_user_id uuid references users(id),
  actor_sub text not null default '',
  action text not null,
  target_type text not null default '',
  target_id text not null default '',
  target_name text not null default '',
  detail jsonb not null default '{}'::jsonb,
  ip text not null default ''
);
create index audit_ts_idx on audit_logs (ts desc);
create index audit_action_idx on audit_logs (action);

insert into groups (name, comment) values ('default', '默认组') on conflict (name) do nothing;
