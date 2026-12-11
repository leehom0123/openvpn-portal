-- 0003 开源化 A 段：可配置设置、品牌 logo、本地用户登录基础
-- settings 单行 JSONB（key=core），启动时由环境变量 seed，之后以库为准
create table settings (
  key text primary key,
  value jsonb not null,
  updated_at timestamptz not null default now()
);

-- 站点 logo（单行）；GET /api/branding/logo 公开读取
create table branding_asset (
  id int primary key check (id = 1),
  mime text not null,
  data bytea not null,
  updated_at timestamptz not null default now()
);

-- B 段本地用户登录用：非空即可用用户名+密码登录（argon2id 编码串）
alter table users add column password_hash text not null default '';
