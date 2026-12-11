-- 0005：用户短域名（命名空间段）。设备域名 = <label>.<shortname>.<域名后缀>；
-- label 从全局唯一放宽为「每用户内唯一」，域名唯一性由 shortname 全局唯一 +
-- (user_id,label) 唯一共同保证。证书 CN 保持 <label>--<sub> 不变（sub 全局唯一），
-- 因此改短域名只改 DNS 解析名，不需要重发任何证书。
begin;

-- 新用户（OIDC 首登 / 管理员直建）用它生成默认短域名：用户名 slug，退化取
-- sub 前 8 位；占用时加序号，再占用加 sub 散列后缀。
create function gen_shortname(p_sub text, p_name text) returns text
language plpgsql as $$
declare
  base text;
  cand text;
  n int := 0;
begin
  base := trim(both '-' from lower(regexp_replace(coalesce(p_name, ''), '[^a-z0-9]+', '-', 'g')));
  if base !~ '^[a-z0-9]([a-z0-9-]{0,24}[a-z0-9])?$' or base like '%--%' then
    base := substr(replace(p_sub, '-', ''), 1, 8);
  end if;
  if base = '' then
    base := 'u' || substr(md5(p_sub), 1, 7);
  end if;
  base := left(base, 26);
  loop
    cand := case when n = 0 then base else left(base, 24) || '-' || n::text end;
    if not exists (select 1 from users where shortname = cand) then
      return cand;
    end if;
    n := n + 1;
    if n > 500 then
      return left(base, 16) || '-' || substr(md5(p_sub || n::text), 1, 8);
    end if;
  end loop;
end $$;

alter table users add column shortname text unique
  check (shortname ~ '^[a-z0-9]([a-z0-9-]{0,24}[a-z0-9])?$' and shortname not like '%--%');

-- 回填：优先取该用户任一设备 label 的最后一段（现行默认 label 为
-- "设备名-用户名"，末段即用户名），否则走 gen_shortname。
do $$
declare
  r record;
  c text;
begin
  for r in select id, sub, name from users order by created_at loop
    select split_part(label, '-', greatest(array_length(string_to_array(label, '-'), 1), 1))
      into c
      from devices
      where user_id = r.id and position('-' in label) > 0
      order by issued_at
      limit 1;
    if c is null or c !~ '^[a-z0-9]([a-z0-9-]{0,24}[a-z0-9])?$' or c like '%--%' then
      c := gen_shortname(r.sub, r.name);
    end if;
    -- 末段撞库时退回生成器
    if exists (select 1 from users u2 where u2.shortname = c and u2.id <> r.id) then
      c := gen_shortname(r.sub, r.name);
    end if;
    update users set shortname = c where id = r.id;
  end loop;
end $$;

alter table users alter column shortname set not null;

-- label 全局唯一 → 每用户命名空间内唯一
alter table devices drop constraint devices_label_key;
alter table devices add constraint devices_user_label_key unique (user_id, label);

commit;
