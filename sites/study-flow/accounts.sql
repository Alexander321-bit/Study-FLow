begin;
create table if not exists public.study_plans (
  owner_id uuid primary key references auth.users(id) on delete cascade,
  revision uuid not null,
  saved_at timestamptz not null default now(),
  snapshot text not null check (length(snapshot) between 1 and 44739244),
  previous_snapshot text
);
alter table public.study_plans enable row level security;
revoke all on public.study_plans from public, anon, authenticated;
grant select(owner_id,revision,saved_at,snapshot) on public.study_plans to authenticated;
drop policy if exists own_plan on public.study_plans;
create policy own_plan on public.study_plans for select to authenticated
  using (owner_id = (select auth.uid()));

-- A stale browser cannot replace a newer snapshot, even on concurrent inserts.
create or replace function public.save_study_plan(client_owner uuid, expected uuid, content text)
returns uuid language plpgsql security definer set search_path = '' as $$
declare
  account uuid := auth.uid();
  updated uuid;
begin
  if account is null or account is distinct from client_owner then raise exception 'Authentication required'; end if;
  if expected is null then
    insert into public.study_plans(owner_id, revision, snapshot)
      values (account, gen_random_uuid(), content)
      on conflict (owner_id) do nothing returning revision into updated;
  else
    update public.study_plans set previous_snapshot = snapshot, snapshot = content,
      revision = gen_random_uuid(), saved_at = now()
      where owner_id = account and revision = expected returning revision into updated;
  end if;
  return updated;
end;
$$;
revoke all on function public.save_study_plan(uuid,uuid,text) from public, anon;
grant execute on function public.save_study_plan(uuid,uuid,text) to authenticated;
commit;
