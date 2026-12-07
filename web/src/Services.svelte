<script>
  import { ago, dur, href, label, why } from './lib.js';
  import Footer from './Footer.svelte';

  let { now, board, phone = false } = $props();

  // Each host's heading folds its list, like the board's MACHINES heading. A phone starts with
  // every host closed; a closed host still shows the services that are not well.
  let opened = $state({}); // host -> true or false once its heading is pressed
  const isOpen = (m) => opened[m.name] ?? !phone;

  let data = $state(null);
  let error = $state('');
  let lastOk = $state(0);
  // Like the board: past this without an answer, the list stops vouching for anything.
  let lost = $derived(!data || now - lastOk > 60000);

  async function load() {
    try {
      const r = await fetch('/api/services', { cache: 'no-store' });
      if (!r.ok) throw new Error(`${r.status}`);
      data = await r.json();
      lastOk = Date.now();
      error = '';
    } catch (e) {
      error = String(e.message || e);
    }
  }
  // "Loading…" only once the first answer is half a second late.
  let slow = $state(false);
  $effect(() => {
    const t = setTimeout(() => (slow = true), 500);
    return () => clearTimeout(t);
  });
  $effect(() => {
    load();
    const t = setInterval(load, 10000);
    return () => clearInterval(t);
  });

  // A machine that stopped reporting vouches for none of its services, like a lost page.
  const gone = (m) => lost || (m.stale && !m.asleep);

  // "Up 4d", "Ran 21h ago", "Ran Nov 3", "Failed 45h"; a sleeping machine's daemons say Asleep.
  function last(m, u) {
    if (gone(m)) return '';
    if (m.asleep && u.state === 'up') return 'Asleep';
    const word = u.state === 'ok' ? 'Ran' : u.state.charAt(0).toUpperCase() + u.state.slice(1);
    if (!u.since) return word;
    const ms = now - Date.parse(u.since);
    // An ok job's time is its last clean finish; the others are how long it has been so.
    return u.state === 'ok' ? `${word} ${ago(ms, now)}` : `${word} ${dur(ms)}`;
  }
  function cls(m, u) {
    if (lost) return 'off';
    if (m.asleep && u.state === 'up') return 'asleep';
    if (u.state === 'failed' || u.state === 'down') return 'late';
    if (!u.row && u.state !== 'off' && u.state !== 'idle') return 'norow';
    if (u.state === 'off' || u.state === 'idle') return 'off';
    return '';
  }

  // Each service's row label links to that row's page. The label is a row's name, so a
  // name two rows share links nowhere rather than to the wrong one.
  let rowIds = $derived.by(() => {
    const ids = new Map();
    for (const g of board?.groups ?? []) {
      for (const r of g.rows) ids.set(r.name, ids.has(r.name) ? '' : r.id);
    }
    return ids;
  });
  // The services no row watches, gathered at the top so they are not hunted for.
  let uncovered = $derived((data?.machines ?? []).flatMap((m) => m.units.filter((u) => cls(m, u) === 'norow').map((u) => ({ m, u }))));

  let columns = $derived.by(() => {
    const ms = data?.machines ?? [];
    const total = ms.reduce((n, m) => n + m.units.length, 0);
    const a = [], b = [];
    let n = 0;
    for (const m of ms) {
      if (b.length === 0 && n + m.units.length / 2 <= total / 2) {
        a.push(m);
        n += m.units.length;
      } else b.push(m);
    }
    return [a, b];
  });
</script>

{#if lost && data}
  <p class="banner">No signal for {dur(now - lastOk)}: this list may be out of date.</p>
{:else if error && !data}
  <p class="banner">Could not load the services: {why(error)}. <button class="btn" type="button" onclick={load}>Try again</button></p>
{:else if !data && slow}
  <p class="empty">Loading…</p>
{:else if data && !data.machines?.length}
  <p class="empty">No services yet.</p>
{/if}

<!-- One service. The whole line opens the row that covers it, if one does. -->
{#snippet svc(m, u, where)}
  {@const to = u.row ? rowIds.get(u.row) : ''}
  <svelte:element this={to ? 'a' : 'div'} class="svc {gone(m) ? 'off' : cls(m, u)}" class:lost={gone(m)} href={to ? href(to) : undefined}>
    <i class="rule"></i>
    <span class="nm title">{u.name}</span>
    <span class="rw">{where}</span>
    <span class="ls num">{last(m, u)}</span>
  </svelte:element>
{/snippet}

{#if uncovered.length}
  <section>
    <header>
      <h2 class="label">NO ROW</h2>
      <span class="count num">{uncovered.length}</span>
    </header>
    <div class="block">{#each uncovered as { m, u } (`${m.name}/${u.name}`)}{@render svc(m, u, m.name)}{/each}</div>
  </section>
{/if}
<div class="cols">
  {#each columns as col, ci (ci)}
    <div class="col">
      {#each col as m (m.name)}
        {@const units = isOpen(m) ? m.units : m.units.filter((u) => cls(m, u) === 'late' || cls(m, u) === 'norow')}
        <section>
          <header>
            <h2 class="label"><button class="gtoggle" type="button" aria-expanded={isOpen(m)} onclick={() => (opened[m.name] = !isOpen(m))}>
              {m.name}
              <svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d={isOpen(m) ? 'M6 15l6-6 6 6' : 'M6 9l6 6 6-6'} /></svg>
            </button></h2>
            <span class="count num">{m.stale && !m.asleep ? 'Not reporting · ' : ''}{m.units.length}</span>
          </header>
          {#if units.length}<div class="block">
            {#each units as u (u.name)}
              {@render svc(m, u, u.row ? label(u.row) : u.state === 'off' || u.state === 'idle' ? '' : 'No row')}
            {/each}
          </div>{/if}
        </section>
      {/each}
    </div>
  {/each}
</div>
<Footer text={lastOk ? `Updated ${dur(now - lastOk)} ago` : 'No answer yet'} />

<style>
  .cols { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 0 var(--s5); align-items: start; }
  .col { display: flex; flex-direction: column; }
  @media (max-width: 1100px) { .cols { grid-template-columns: minmax(0, 1fr); } }
  section { display: flex; flex-direction: column; gap: var(--s1); margin-bottom: var(--s4); }
  header { display: flex; align-items: center; justify-content: space-between; gap: var(--s3); }
  /* As the board's .gtoggle. */
  .gtoggle { position: relative; display: inline-flex; align-items: center; gap: 6px; padding: 0; border: 0; background: none; color: inherit; font: inherit; letter-spacing: inherit; text-transform: inherit; cursor: pointer; }
  @media (hover: hover) { .gtoggle:hover { color: var(--text); } }
  @media (pointer: coarse) { .gtoggle::after { content: ''; position: absolute; inset: -13px -8px; } }
  .count { font-size: var(--t-micro); color: var(--dim); }
  .svc { display: grid; grid-template-columns: 3px minmax(0, 1fr) 110px 84px; column-gap: var(--s2); align-items: center; min-height: 24px; padding: 0 var(--s2); }
  @media (hover: hover) { a.svc:hover { background: var(--raised); } }
  .rule { align-self: stretch; margin: 3px 0; }
  .nm { font-size: var(--t-dense); color: var(--dim); }
  .rw { font-size: var(--t-micro); color: var(--dim); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .ls { font-size: var(--t-micro); color: var(--dim); text-align: right; white-space: nowrap; }
  /* A well service has no mark. Late and uncovered ones are amber; asleep, off, a machine
     that stopped reporting and a page that lost the cockpit are a plain grey mark. */
  .svc.late .rule, .svc.norow .rule { background: var(--amber); }
  .svc.late .nm, .svc.norow .nm { color: var(--text); }
  .svc.late .ls, .svc.norow .rw { color: var(--amber); }
  .svc.asleep .rule, .svc.off .rule, .svc.lost .rule { background: var(--line-strong); }
  @media (max-width: 640px) {
    .svc { grid-template-columns: 3px minmax(0, 1fr) 70px 80px; }
  }
  /* The narrowest phones: the name gets what the other two columns can spare. */
  @media (max-width: 360px) {
    .svc { grid-template-columns: 3px minmax(0, 1fr) 62px 80px; column-gap: var(--s1); }
  }
  @media (pointer: coarse) { .svc { min-height: var(--tap); } }
</style>
