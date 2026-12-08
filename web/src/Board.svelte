<script>
  import Problems from './Problems.svelte';
  import Footer from './Footer.svelte';
  import Gauges from './Gauges.svelte';
  import overlay from '$overlay';
  import { SEVERITY, WORD, MAINT, dur, shown, note, since, uptime, href, action, drawn, label } from './lib.js';

  let { board, lost, ranAt, now, phone, refresh } = $props();

  // When the page can't reach the cockpit, nothing on it is vouched for: every state
  // shows as UNKNOWN until an answer comes back. A frozen page must not read ALL GO.
  const eff = (s) => (lost ? 'UNKNOWN' : s);

  // A group of Minecraft servers (every row a minecraft: check) is the MINECRAFT panel at the
  // top: who is on, or why nobody can be.
  const isServer = (r) => (r.parts?.length ? r.parts : [r]).some((p) => p.kind === 'minecraft');
  const serverGroup = (g) => g.rows.length > 0 && g.rows.every(isServer);
  let servers = $derived((board?.groups ?? []).find(serverGroup)?.rows ?? []);
  // An overlay may take groups out (to draw them in its own panels) or merge them.
  let groups = $derived.by(() => {
    const all = (board?.groups ?? []).filter((g) => !serverGroup(g));
    return overlay.groups ? overlay.groups(all) : all;
  });
  // A row whose value an overlay's panel shows instead leaves it out of its line.
  const hidden = (r) => !!overlay.hideValue?.(r);

  // A machine's meters: closed, only the ones out of their normal band or with no reading, so
  // nothing wrong is hidden. MACHINES' heading opens every meter.
  let machinesOpen = $state(false);
  const gaugesFor = (r) => overlay.gauges?.(r, machinesOpen) ?? (machinesOpen ? (r.gauges ?? []) : (r.gauges ?? []).filter((g) => g.value == null || g.band !== 'normal'));

  // What a server line says. A server that answered says its count even at 0/10; one that
  // didn't says DOWN or NO DATA, never a count, so unreachable can't pass for empty.
  function players(r) {
    if (!lost && r.maintenance) return { count: MAINT, names: '' };
    if (lost || !r.players) return { count: r.state === 'FAULT' && !lost ? 'Down' : 'No data', names: '' };
    const p = r.players;
    let names = p.names.join(', ');
    if (p.online > p.names.length && p.names.length) names += ` +${p.online - p.names.length}`;
    return { count: `${p.online}/${p.max}`, names };
  }
  // The line beside a server: who is on, or, when it answers at home but something about
  // the way in is wrong, what that is.
  function serverNote(r, p) {
    if (p.names) return p.names;
    if (r.state === 'GO') return '';
    return r.players ? (r.parts?.find((x) => x.id === r.lead)?.about ?? '') : '';
  }

  // How many are on across the servers: the MINECRAFT panel is highlighted above 0.
  let online = $derived(lost ? 0 : servers.reduce((n, r) => n + (r.players?.online ?? 0), 0));
  // Nobody on and every server answering as it should: the servers fold to one line, their
  // counts side by side. Anyone on, or a server not GO, and both show again.
  let mcFold = $derived(!lost && servers.length > 0 && online === 0 && servers.every((r) => r.players && drawn(r) === 'GO'));
  // On a phone with something wrong the servers drop into the rows, unless someone is on. Folded,
  // the line goes below the rows.
  let mcPanel = $derived(!mcFold && (!phone || board?.state === 'GO' || online > 0));

  // Phone, with something wrong: groups worst-first, with the
  // servers as a group of their own.
  let ordered = $derived.by(() => {
    if (!phone || !board || board.state === 'GO') return groups;
    const all = [...groups];
    if (servers.length && !mcPanel && !mcFold) all.push({ name: 'minecraft', state: worstOf(servers), rows: servers, mc: true });
    return all.sort((a, b) => SEVERITY[b.state] - SEVERITY[a.state]);
  });
  function worstOf(rows) {
    return rows.filter((r) => !r.off && !r.maintenance && !r.dismissed).reduce((w, r) => (SEVERITY[r.state] > SEVERITY[w] ? r.state : w), 'GO');
  }

  // Desktop: two columns, groups kept in checks.yaml order, split to balance rows.
  let columns = $derived.by(() => {
    const total = groups.reduce((n, g) => n + g.rows.length, 0);
    const a = [], b = [];
    let n = 0;
    for (const g of groups) {
      if (b.length === 0 && n + g.rows.length / 2 <= total / 2) {
        a.push(g);
        n += g.rows.length;
      } else b.push(g);
    }
    return [a, b];
  });

  function phoneValue(r) {
    if (hidden(r)) return '';
    const v = shown(r);
    if (v) return v;
    if (r.off) return 'Off';
    if (r.state === 'FAULT') return 'Down';
    if (r.state === 'UNKNOWN') return r.detail.startsWith('stale') ? 'Stale' : 'No data';
    if (r.state === 'HOLD') return 'Late';
    return '';
  }
</script>

<!-- A row's link, and under it a HOLD or FAULT row's terminal action. A link can't sit inside
     the row's own link, so those two share a wrapper; every other row is its link alone. -->
{#snippet acted(r, st, link)}
  {@const a = lost ? null : action(r)}
  {#if a}
    <div class="acted {st}">
      {@render link()}
      <a class="btn" href={a.href} title={a.title}>{a.text}</a>
    </div>
  {:else}
    {@render link()}
  {/if}
{/snippet}

{#snippet row(r, mc)}
  {@const st = lost ? 'UNKNOWN' : drawn(r)}
  {#snippet link()}
  <a class="row {st}" class:lost class:live={!!shown(r) && !r.plain && !r.asleep && !r.maintenance && !hidden(r)} href={href(r.id)} title={r.detail}>
    <i class="rule"></i>
    <span class="name title">{label(r.name)}</span>
    <span class="val">{mc ? players(r).count : phone ? phoneValue(r) : hidden(r) ? '' : shown(r)}</span>
    <span class="strip">
      {#each r.strip ?? Array(24).fill('UNKNOWN') as s, i (i)}<i class={lost ? 'UNKNOWN' : s}></i>{/each}
    </span>
    <span class="since">{lost || uptime(r) ? '' : since(r, now)}</span>
    {#if !lost && note(r)}<span class="note">{note(r)}</span>{/if}
  </a>
  {/snippet}
  <!-- A machine's meters sit under its row, as one line of the block. With no reading at all
       (asleep, or silent) the row's own word says it, and there is no row of blanks. -->
  {@const shownGauges = !lost && r.gauges?.some((x) => x.value != null) ? gaugesFor(r) : []}
  {#if shownGauges.length}
    <div class="machine">
      {@render acted(r, st, link)}
      <Gauges gauges={shownGauges} />
    </div>
  {:else}
    {@render acted(r, st, link)}
  {/if}
{/snippet}

{#snippet group(g)}
  <section>
    <header>
      {#if g.name === 'machines'}
        <h2><button class="gtoggle" type="button" aria-expanded={machinesOpen} onclick={() => (machinesOpen = !machinesOpen)}>
          MACHINES
          <svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d={machinesOpen ? 'M6 15l6-6 6 6' : 'M6 9l6 6 6-6'} /></svg>
        </button></h2>
      {:else}
        <h2>{g.name.toUpperCase()}</h2>
      {/if}
      <!-- A group's badge only when something in it is wrong: a Go there repeats its quiet rows. -->
      {#if !phone && eff(g.state) !== 'GO'}<span class="badge small {eff(g.state)}">{WORD[eff(g.state)]}</span>{/if}
    </header>
    <div class="block">{#each g.rows as r (r.id)}{@render row(r, g.mc)}{/each}</div>
  </section>
{/snippet}

{#if board && !lost && (board.problems.length || board.dismissed?.length || board.maintenance?.length)}
  <Problems problems={board.problems} groups={board.groups} dismissed={board.dismissed ?? []} maintenance={board.maintenance ?? []} extra={board.extra} all {now} {refresh} />
{/if}

<!-- The folded MINECRAFT line: each count opens its server. -->
{#snippet mcLine()}
  <section class="mcline">
    <h2>MINECRAFT</h2>
    <span class="mccounts num">
      {#each servers as r, i (r.id)}
        {#if i}<span class="dot">·</span>{/if}
        <a href={href(r.id)} title={`${label(r.name)}: ${players(r).count} on`}><span class="mcname">{label(r.name)}</span> {players(r).count}</a>
      {/each}
    </span>
  </section>
{/snippet}

{#if board && mcFold && !(phone && board.state !== 'GO')}
  {@render mcLine()}
{/if}

{#if board && servers.length && mcPanel}
  <section class="mc" class:live={online > 0}>
    <header>
      <h2>MINECRAFT</h2>
      {#if online > 0}<span class="onmeta num">{online} online</span>{/if}
    </header>
    <div class="block">
{#each servers as r (r.id)}
      {@const p = players(r)}
      {@const st = lost ? 'UNKNOWN' : drawn(r)}
      {#snippet link()}
      <a class="srv {st}" class:lost class:on={!lost && r.players?.online > 0} href={href(r.id)} title={r.detail}>
        <i class="rule"></i>
        <span class="sname">{label(r.name)}</span>
        <span class="scount">{p.count}</span>
        <span class="snames">{lost ? '' : serverNote(r, p)}</span>
        <span class="since">{lost || uptime(r) ? '' : since(r, now)}</span>
      </a>
      {/snippet}
      {@render acted(r, st, link)}
    {/each}
</div>
  </section>
{/if}

<!-- An overlay's own panels. On a phone with something wrong they go below the rows: they are
     information. -->
{#if board && overlay.Panels && !(phone && board.state !== 'GO')}
  <overlay.Panels {board} {lost} {now} {phone} />
{/if}

{#if board}
  {#if phone}
    <div class="groups">{#each ordered as g (g.name)}{@render group(g)}{/each}</div>
    {#if board.state !== 'GO'}
      {#if mcFold}{@render mcLine()}{/if}
      {#if overlay.Panels}<overlay.Panels {board} {lost} {now} {phone} />{/if}
    {/if}
  {:else}
    <div class="groups two">
      {#each columns as col, ci (ci)}
        <div class="col">{#each col as g (g.name)}{@render group(g)}{/each}</div>
      {/each}
    </div>
  {/if}
{/if}

<!-- History FAILING shows on a phone too: HC OK is worth the room only at a desk, a failing history everywhere. -->
<Footer
  text={ranAt ? `Updated ${dur(now - ranAt)} ago${!phone && board?.heartbeat ? ` · HC ${board.heartbeat}` : ''}${board?.history ? ` · History ${board.history}` : ''}${!phone && board?.alerts ? ` · Alerts ${board.alerts.toLowerCase()}` : ''}` : 'No answer yet'}
/>

<style>
  .groups { display: flex; flex-direction: column; }
  .groups.two { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 0 var(--s5); align-content: start; flex: 1; }
  .col { display: flex; flex-direction: column; }
  /* A desktop window too narrow for two columns: one column, the second column's groups after the first's, so checks.yaml order holds. */
  @media (max-width: 1100px) { .groups.two { grid-template-columns: minmax(0, 1fr); } }

  section { display: flex; flex-direction: column; gap: var(--s1); margin-bottom: var(--s4); }
  section.mc { margin-bottom: 0; }
  header { display: flex; align-items: center; justify-content: space-between; gap: var(--s3); min-height: 18px; }
  /* MACHINES' heading opens every machine's meters, the way Details opens a problem. */
  .gtoggle { position: relative; display: inline-flex; align-items: center; gap: 6px; padding: 0; border: 0; background: none; color: inherit; font: inherit; letter-spacing: inherit; cursor: pointer; }
  @media (hover: hover) { .gtoggle:hover { color: var(--text); } }
  @media (pointer: coarse) { .gtoggle::after { content: ''; position: absolute; inset: -13px -8px; } }
  h2 { margin: 0; font-size: var(--t-micro); font-weight: 600; letter-spacing: 0.05em; color: var(--dim); }

  /* A row is six fixed slots, so the figures need no labels. The mark down its left edge is
     empty while all is well. */
  .rule { align-self: stretch; grid-row: 1 / -1; margin: 3px 0; }
  .row {
    display: grid;
    grid-template-columns: 3px 116px 70px minmax(0, 1fr) 76px;
    column-gap: var(--s2);
    align-items: center;
    align-content: center;
    min-height: 24px;
    padding-right: var(--s2);
  }
  .name { font-size: var(--t-dense); color: var(--dim); }
  .val { font-family: var(--mono); font-size: var(--t-dense); text-align: right; color: var(--dim); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .since { font-family: var(--mono); font-size: var(--t-micro); text-align: right; color: var(--dim); white-space: nowrap; }
  /* A GO row's note: worth knowing, not worth a colour. It sits under the name. */
  .row:has(.note) { padding-top: var(--s1); }
  .note { grid-column: 2 / -1; padding-bottom: var(--s1); font-size: var(--t-micro); color: var(--dim); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .row, .srv { padding-left: var(--s2); }
  @media (hover: hover) { .row:hover, .srv:hover { background: var(--raised); } }

  /* GO: quiet. A live number reads in full ink, a plain one stays grey. */
  .row.GO.live .val { color: var(--text); }
  .row.HOLD .rule { background: var(--amber); }
  .row.HOLD .name { color: var(--text); }
  .row.HOLD .val, .row.HOLD .since { color: var(--amber); }
  .row.FAULT .rule { background: var(--red); }
  .row.FAULT .name { color: var(--text); }
  .row.FAULT .val, .row.FAULT .since { color: var(--red); }
  /* UNKNOWN looks nothing like GO: a broken mark, and its Stale or No data reads in full ink,
     because it could be anything and needs a look. OFF is expected: a plain grey mark. A page
     that lost the cockpit marks every row that way. */
  .row.OFF .rule, .row.MAINT .rule, .row.UNKNOWN.lost .rule, .row.ASLEEP .rule { background: var(--line-strong); }
  .row.UNKNOWN:not(.lost) .rule { background: repeating-linear-gradient(var(--dim) 0 3px, transparent 3px 6px); }
  .row.UNKNOWN:not(.lost) .name, .row.UNKNOWN:not(.lost) .val, .row.UNKNOWN:not(.lost) .since { color: var(--text); }

  /* A row's action: a button under the name, so the six slots stay in line. One mark runs down
     the row and its button. */
  .acted { position: relative; }
  .acted > .btn { margin: 0 0 var(--s1) calc(var(--s2) * 2 + 3px); }
  .acted.HOLD::before, .acted.FAULT::before { content: ''; position: absolute; top: 3px; bottom: 3px; left: var(--s2); width: 3px; background: var(--amber); }
  .acted.FAULT::before { background: var(--red); }

  /* The MINECRAFT panel. Same rules as the rows: no colour while all is well, nothing moves. */
  .srv { display: grid; grid-template-columns: 3px 70px 62px minmax(0, 1fr) 76px; column-gap: var(--s2); align-items: center; min-height: 30px; padding-right: var(--s2); }
  .sname { font-size: var(--t-dense); color: var(--dim); }
  .scount { font-family: var(--mono); font-size: var(--t-body); font-weight: 500; text-align: right; color: var(--dim); white-space: nowrap; }
  .snames { font-size: var(--t-dense); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  /* Someone is on: the panel takes the accent, which
     marks what is new and is no status, and the server's line reads larger. A fault's red,
     below, still wins on its own line. */
  section.mc.live .block { border-color: var(--accent); background: var(--accent-tint); }
  .onmeta { font-size: var(--t-micro); font-weight: 600; color: var(--accent-text); }
  .srv.on .rule { background: var(--accent); }
  .srv.on .sname { color: var(--text); font-weight: 600; }
  .srv.on .scount { font-size: var(--t-title); color: var(--accent-text); }
  .srv.on .snames { font-weight: 600; color: var(--accent-text); }
  @media (hover: hover) { section.mc.live .srv:hover { background: var(--hover); } }
  .srv.HOLD .rule { background: var(--amber); }
  .srv.HOLD .snames, .srv.HOLD .since { color: var(--amber); }
  .srv.FAULT .rule { background: var(--red); }
  .srv.FAULT .scount, .srv.FAULT .since, .srv.FAULT .snames { color: var(--red); }
  .srv.FAULT .sname { color: var(--text); }
  .srv.OFF .rule, .srv.MAINT .rule, .srv.UNKNOWN.lost .rule { background: var(--line-strong); }
  .srv.UNKNOWN:not(.lost) .rule { background: repeating-linear-gradient(var(--dim) 0 3px, transparent 3px 6px); }
  .srv.UNKNOWN:not(.lost) .sname, .srv.UNKNOWN:not(.lost) .scount, .srv.UNKNOWN:not(.lost) .since { color: var(--text); }

  /* Minecraft folded: one line, the counts in grey. */
  .mcline { flex-direction: row; align-items: center; gap: var(--s3); min-height: 30px; margin: 0; border-bottom: 1px solid var(--line); }
  /* Many servers or long names wrap to a second line, a name and its count kept together, so a phone never scrolls sideways. */
  .mccounts { display: flex; flex-wrap: wrap; align-items: center; gap: var(--s1) 6px; min-width: 0; font-family: var(--mono); font-size: var(--t-dense); color: var(--dim); }
  .mccounts a { position: relative; color: inherit; text-decoration: none; white-space: nowrap; }
  .mcname { font-family: var(--sans); }
  @media (hover: hover) { .mccounts a:hover { color: var(--text); } }
  @media (pointer: coarse) { .mcline { min-height: var(--tap); } .mccounts { row-gap: var(--s5); } .mccounts a::after { content: ''; position: absolute; inset: -14px -8px; } }

  /* A narrow desktop window, one column wide: tighter rows, so more of the board fits.
     Type sizes stay. */
  @media (min-width: 641px) and (max-width: 1100px) {
    section { gap: 2px; margin-bottom: var(--s2); }
    section.mc { margin-bottom: 0; }
    .row { min-height: 20px; }
    .name { line-height: 18px; }
    .note { padding-bottom: 2px; line-height: 14px; }
    .srv { min-height: 24px; }
    .row:has(.note) { padding-top: 2px; }
  }

  @media (max-width: 640px) {
    .row { grid-template-columns: 3px minmax(0, 1fr) 70px 84px; min-height: 32px; }
    .row .since { display: none; }
    .strip :global(i:nth-child(-n + 12)) { display: none; }
    .note { white-space: normal; }
    .srv { grid-template-columns: 3px 62px 54px minmax(0, 1fr); }
    .srv .snames { white-space: normal; }
    .srv .since { display: none; }
  }

  /* Touch: everything pressable is 44px tall. */
  @media (pointer: coarse) { .row, .srv { min-height: var(--tap); } }
</style>
