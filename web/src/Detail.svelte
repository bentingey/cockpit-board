<script>
  import overlay from '$overlay';
  import { dur, clock, day, hm, exact, since, value, drawn, label, WORD, why, apiPath, action, MAINT } from './lib.js';

  let { id, now } = $props();

  let data = $state(null);
  let error = $state('');
  let lastOk = $state(0);

  // The row this answer is for: one that lands after the page moved to another row is dropped,
  // so row A's checks never show under row B's name.
  async function load() {
    const want = id;
    try {
      const r = await fetch(`/api/rows/${apiPath(want)}`, { cache: 'no-store' });
      if (!r.ok) throw new Error(`${r.status} ${(await r.text()).trim()}`);
      const got = await r.json();
      if (want !== id) return;
      data = got;
      lastOk = Date.now();
      error = '';
    } catch (e) {
      if (want !== id) return;
      error = String(e.message || e);
    }
  }

  // "Loading…" only once the first answer is half a second late.
  let slow = $state(false);
  $effect(() => {
    id;
    slow = false;
    const t = setTimeout(() => (slow = true), 500);
    return () => clearTimeout(t);
  });
  $effect(() => {
    id;
    data = null;
    load();
    const t = setInterval(load, 10000);
    return () => clearInterval(t);
  });

  // As on the board: a minute without an answer before the page stops vouching for itself.
  let lost = $derived(!data || now - lastOk > 60000);
  let reconnecting = $derived(!lost && !!error);
  let row = $derived(data?.row);
  let h = $derived(data?.history);
  let state = $derived(lost ? 'UNKNOWN' : row ? drawn(row) : 'UNKNOWN');
  let act = $derived(row && !lost ? action(row) : null);
  let rule = $derived(['OFF', 'ASLEEP', 'MAINT'].includes(state) ? 'UNKNOWN' : state);
  // The check the row's value comes from, for the tiles and the list.
  let lead = $derived(row?.parts?.find((p) => p.id === row.lead) ?? row);

  let tiles = $derived.by(() => {
    if (!row) return [];
    const t = [];
    if (value(row) && !long(row)) t.push({ v: value(row), l: 'Value', live: true });
    t.push({ v: dur(now - Date.parse(row.since)), l: `${WORD[drawn(row)]} for` });
    t.push({ v: h?.uptime_pct == null ? '—' : `${h.uptime_pct >= 99.95 ? '100' : h.uptime_pct.toFixed(1)}%`, l: 'Uptime, 90 days' });
    if (row.latency_ms != null) t.push({ v: `${row.latency_ms}ms`, l: 'Latency' });
    t.push({ v: row.checked_at ? `${dur(now - Date.parse(row.checked_at))}` : '—', l: row.kind === 'fact' ? 'Evaluated' : 'Checked', suffix: row.checked_at ? ' ago' : '' });
    return t.slice(0, 4);
  });

  // The 24h sparkline, when the row has numbers to chart.
  let spark = $derived.by(() => {
    const s = h?.samples ?? [];
    if (s.length < 2) return null;
    const vals = s.map((x) => x.value);
    const lo = Math.min(...vals), hi = Math.max(...vals);
    // A number that never moved is no chart: the page shows the state strip instead.
    if (lo === hi) return null;
    return { bars: vals.map((v) => 8 + (92 * (v - lo)) / (hi - lo)), lo, hi, last: vals.at(-1) };
  });

  // A value too wide for its column (a long multi-field reading) is printed in the detail column.
  const long = (x) => value(x).length > 8;
  const partDetail = (p) => (long(p) ? [value(p), p.detail].filter(Boolean).join(' · ') : p.detail);

  // The row's own change and its check's change are the same event, said twice: keep the check's.
  let events = $derived.by(() => {
    const all = h?.events ?? [];
    if (!row) return all;
    const minute = (e) => e.at.slice(0, 16);
    return all.filter((e) => e.check !== row.id || !all.some((o) => o.check !== e.check && o.check.startsWith(`${row.id}/`) && minute(o) === minute(e) && o.to === e.to));
  });
  // Under the name: the group, unless it is the name again, and where it runs: the row's machine or place for a
  // row of several checks, where a single check points otherwise.
  let sub = $derived(row ? [row.group.toUpperCase() === row.name.toUpperCase() ? '' : label(row.group.toUpperCase()), row.parts ? (row.where ?? '') : `${row.from ? `${row.from} ` : ''}${row.target}`].filter(Boolean).join(' · ') : '');
  let summary = $derived(row ? [row.detail, lost ? '' : since(row, now)].filter(Boolean).join(' · ') : '');

  const eventClass = (to) => (['OFF', 'ASLEEP', 'MAINT'].includes(to) ? 'UNKNOWN' : to);
  const change = (e) => `${e.from === '-' ? 'first seen' : (WORD[e.from] ?? e.from)} → ${WORD[e.to] ?? e.to}`;
  const partName = (check) => (row && check !== row.id ? check.slice(row.id.length + 1) : '');
  const partValue = (p) => (p.asleep ? 'Asleep' : p.maintenance ? MAINT : ['0', '0s'].includes(value(p)) || long(p) ? '' : value(p));
</script>

<main>
  <div class="top">
    <a class="btn ghost back" href="#/">
      <svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M15 6l-6 6 6 6" /></svg>
      Board
    </a>
    {#if reconnecting}<span class="badge UNKNOWN">Reconnecting</span>{/if}
    <span class="clock num">{clock(now)}</span>
  </div>

  {#if error && !data}
    <p class="banner">Could not load this row: {why(error)}. <button class="btn" type="button" onclick={load}>Try again</button></p>
  {:else if !row && slow}
    <p class="empty">Loading…</p>
  {:else if row}
    <div class="head">
      <div class="title-line">
        <h1>{label(row.name)}</h1>
        <span class="badge {rule}">{lost ? 'No signal' : WORD[state]}</span>
      </div>
      {#if sub}<p class="sub">{sub}</p>{/if}
      {#if summary}<p class="detail">{summary}</p>{/if}
    </div>

    <div class="tiles" class:lost style="--n: {tiles.length}">
      {#each tiles as t (t.l)}
        <div class="tile">
          <div class="tv num {t.live ? rule : ''}">{t.v}{t.suffix ?? ''}</div>
          <div class="tl">{t.l}</div>
        </div>
      {/each}
    </div>

    {#if row.parts}
      <section>
        <header><h2 class="label">CHECKS</h2><span class="meta num">{row.parts.length}</span></header>
        <div class="block">
          {#each row.parts as p (p.id)}
            {@const st = lost ? 'UNKNOWN' : drawn(p)}
            <div class="part {st}" class:lost title={p.target}>
              <i class="rule"></i>
              <span class="pn title">{p.name}</span>
              <span class="pd">{partDetail(p)}</span>
              <span class="pv">{partValue(p)}</span>
              <span class="ps">{lost ? '' : since(p, now)}</span>
            </div>
          {/each}
        </div>
      </section>
    {/if}

    <!-- The machine's own list for the row's lead check, such as a machine's failed units. -->
    {#if !lost && lead?.list?.length}
      <section>
        <header><h2 class="label">{overlay.listTitles?.[lead.target] ?? lead.name}</h2><span class="meta num">{lead.list.length}</span></header>
        <div class="list">
          {#each lead.list as line, i (i)}
            {@const [what, who, ...rest] = line.split('\t')}
            <span class="what">{what}</span><span class="who">{who ?? ''}</span><span class="because">{rest.join(' ')}</span>
          {/each}
        </div>
      </section>
    {/if}

    <section>
      <header><h2 class="label">90 DAYS</h2><span class="meta num">{h?.uptime_pct == null ? 'No data' : `${h.uptime_pct.toFixed(2)}%`}</span></header>
      <div class="strip days">{#each h?.days ?? [] as s, i (i)}<i class={s}></i>{/each}</div>
      <div class="ends num"><span>{h ? day(Date.parse(h.first_day + 'T12:00:00')) : ''}</span><span>Today</span></div>
    </section>

    <section>
      {#if spark}
        <header><h2 class="label">24 HOURS</h2><span class="meta num">{spark.lo}–{spark.hi} · now {spark.last}</span></header>
        <div class="spark">{#each spark.bars as b, i (i)}<i style="height: {b}%"></i>{/each}</div>
      {:else}
        <header><h2 class="label">24 HOURS</h2></header>
        <div class="strip tall">{#each row.strip ?? [] as s, i (i)}<i class={s}></i>{/each}</div>
      {/if}
    </section>

    <section>
      <header><h2 class="label">EVENTS</h2></header>
      {#if events.length}
        <div class="block">
          {#each events as e, i (i)}
            {@const t = Date.parse(e.at)}
            <div class="event {eventClass(e.to)}">
              <i class="rule"></i>
              <span class="when num" title={exact(t)}>{now - t < 86400000 ? hm(t) : day(t)}</span>
              <span class="what">{partName(e.check) ? `${partName(e.check)}: ` : ''}{change(e)}{e.detail ? ` · ${e.detail}` : ''}</span>
            </div>
          {/each}
        </div>
      {:else}
        <p class="empty">No changes recorded.</p>
      {/if}
    </section>

    <!-- The cockpit runs nothing: the link starts a terminal on the machine it's read on. -->
    {#if act}
      <div class="action">
        <a class="btn primary" href={act.href} title={act.title}>{act.text}</a>
      </div>
    {/if}
  {/if}
</main>

<style>
  main { max-width: 760px; margin: 0 auto; display: flex; flex-direction: column; gap: var(--s4);
    padding: calc(env(safe-area-inset-top) + var(--s2)) max(var(--s5), env(safe-area-inset-right)) calc(env(safe-area-inset-bottom) + var(--s5)) max(var(--s5), env(safe-area-inset-left)); }
  .top { display: flex; align-items: center; justify-content: space-between; gap: var(--s3); min-height: 46px; border-bottom: 1px solid var(--line); }
  /* The chevron lines up with the page's edge. */
  .back { margin-left: calc(-1 * var(--s3)); }
  .clock { font-size: var(--t-micro); color: var(--dim); }
  .top .badge { margin-left: auto; }

  .head { display: flex; flex-direction: column; gap: var(--s1); }
  .title-line { display: flex; align-items: center; justify-content: space-between; gap: var(--s3); }
  h1 { margin: 0; min-width: 0; font-size: var(--t-page); font-weight: 600; line-height: 1.35; overflow-wrap: anywhere; }
  .sub { margin: 0; font-size: var(--t-micro); color: var(--dim); overflow-wrap: anywhere; }
  .detail { margin: 0; color: var(--dim); overflow-wrap: anywhere; }

  /* One outlined box of figures, divided by hairlines. */
  .tiles { display: grid; grid-template-columns: repeat(var(--n, 4), minmax(0, 1fr)); gap: 1px; background: var(--line); border: 1px solid var(--line); border-radius: var(--r-m); overflow: hidden; }
  .tile { display: flex; flex-direction: column; gap: var(--s1); min-width: 0; padding: var(--s3); background: var(--panel); }
  .tv { font-size: var(--t-title); font-weight: 600; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .tv.HOLD { color: var(--amber); }
  .tv.FAULT { color: var(--red); }
  .tiles.lost .tv { color: var(--dim); }
  .tl { font-size: var(--t-micro); color: var(--dim); }

  section { display: flex; flex-direction: column; gap: var(--s1); }
  header { display: flex; align-items: center; justify-content: space-between; gap: var(--s3); }
  .meta { font-size: var(--t-micro); color: var(--dim); }

  .rule { align-self: stretch; margin: 3px 0; }
  .part { display: grid; grid-template-columns: 3px 150px minmax(0, 1fr) 60px 76px; column-gap: var(--s2); align-items: center; min-height: 28px; padding: 0 var(--s2); }
  .pn { color: var(--dim); }
  .pd { font-size: var(--t-micro); color: var(--dim); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .pv, .ps { font-family: var(--mono); font-size: var(--t-micro); color: var(--dim); text-align: right; white-space: nowrap; }
  .part.HOLD .rule, .event.HOLD .rule { background: var(--amber); }
  .part.HOLD .pn, .part.FAULT .pn { color: var(--text); }
  .part.HOLD .pv, .part.HOLD .ps { color: var(--amber); }
  .part.FAULT .rule, .event.FAULT .rule { background: var(--red); }
  .part.FAULT .pv, .part.FAULT .ps { color: var(--red); }
  /* UNKNOWN is a broken mark and full ink; off, asleep and a lost page a plain grey one. */
  .part.OFF .rule, .part.ASLEEP .rule, .part.MAINT .rule, .part.UNKNOWN.lost .rule { background: var(--line-strong); }
  .part.UNKNOWN:not(.lost) .rule, .event.UNKNOWN .rule { background: repeating-linear-gradient(var(--dim) 0 3px, transparent 3px 6px); }
  .part.UNKNOWN:not(.lost) .pn, .part.UNKNOWN:not(.lost) .pv, .part.UNKNOWN:not(.lost) .ps { color: var(--text); }

  .list { display: grid; grid-template-columns: fit-content(40%) fit-content(25%) minmax(0, 1fr); gap: var(--s2) var(--s3); align-items: baseline; padding: var(--s3); background: var(--panel); border: 1px solid var(--line); border-radius: var(--r-m); overflow-wrap: anywhere; }
  .list .what, .because { color: var(--dim); }
  .who { font-weight: 600; }
  .strip.days { height: 30px; gap: 1px; }
  .strip.tall { height: 30px; }
  .ends { display: flex; justify-content: space-between; font-size: var(--t-micro); color: var(--dim); }
  .spark { display: flex; align-items: flex-end; gap: 1px; height: 62px; }
  .spark i { flex: 1; min-height: 2px; background: var(--line-strong); }

  .event { display: grid; grid-template-columns: 3px 60px minmax(0, 1fr); column-gap: var(--s2); align-items: baseline; padding: 6px var(--s2); }
  .when { font-size: var(--t-micro); color: var(--dim); white-space: nowrap; }
  .event .what { color: var(--dim); overflow-wrap: anywhere; }
  .event.FAULT .what, .event.HOLD .what { color: var(--text); }

  .action { display: flex; }

  @media (max-width: 640px) {
    main { padding-left: max(var(--s4), env(safe-area-inset-left)); padding-right: max(var(--s4), env(safe-area-inset-right)); }
    .tiles { grid-template-columns: repeat(2, minmax(0, 1fr)); }
    .tile:last-child:nth-child(odd) { grid-column: span 2; }
    .part { grid-template-columns: 3px minmax(0, 1fr) 54px 76px; }
    .pd { display: none; }
    .list { grid-template-columns: fit-content(50%) minmax(0, 1fr); }
    .because { grid-column: 1 / -1; }
    .action .btn { flex: 1; }
  }
</style>
