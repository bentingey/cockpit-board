<script>
  import { href, dur, label, WORD, MAINT } from './lib.js';
  import Footer from './Footer.svelte';
  import overlay from '$overlay';

  let { board, lost, ranAt, now } = $props();

  // [key, label, short label]; an overlay may give its own (backupColumns).
  const COLUMNS = overlay.backupColumns ?? [
    ['backed-up', 'Backed up', 'Copy'],
    ['offsite', 'Offsite', 'Offsite'],
    ['tested', 'Tested', 'Tested'],
  ];
  // A cell is late when its copy is (HOLD or FAULT); one that isn't running yet is a dash.
  function cell(c) {
    if (!c) return { t: '—', cls: '' };
    if (lost) return { t: c.value, cls: 'unknown' };
    if (c.maintenance) return { t: MAINT, cls: 'off' };
    if (c.asleep) return { t: 'Asleep', cls: 'off' };
    if (c.off) return { t: '—', cls: 'off' };
    if (c.state === 'UNKNOWN') return { t: 'No data', cls: 'unknown' };
    return { t: c.value, cls: c.state === 'GO' ? '' : c.state === 'FAULT' ? 'fault' : 'late' };
  }
  const RULE = { HOLD: 'late', FAULT: 'fault', UNKNOWN: 'unknown' };
  // A column no row has a cell in: a phone leaves it out, a desktop shows its dashes.
  let blank = $derived(new Set(COLUMNS.map(([key]) => key).filter((key) => !(board?.backups ?? []).some((l) => l.cells[key]))));
</script>

{#if board && !board.backups?.length}
  <p class="empty">No backups yet.</p>
{:else if board}
  <div class="block table" class:lost style="--cols: {COLUMNS.length}; --shown: {COLUMNS.length - blank.size || 1}">
    <div class="r heads">
      <i></i><span>Data</span><span class="src">From</span>
      {#each COLUMNS as [key, long, short] (key)}<span class="n" class:blank={blank.has(key)}><span class="lg">{long}</span><span class="sh">{short}</span></span>{/each}
    </div>
    {#each board.backups as line (line.name)}
      {@const rule = lost ? 'lost' : (RULE[line.state] ?? '')}
      <div class="r {rule}">
        <i class="rule"></i>
        <!-- A row that isn't well says so in a word, not by its colour alone. -->
        <span class="nm"><span class="title">{label(line.name)}</span>{#if !lost && RULE[line.state]}<small>{WORD[line.state]}</small>{/if}</span>
        <span class="src">{line.from}</span>
        {#each COLUMNS as [key] (key)}
          {@const c = cell(line.cells[key])}
          <svelte:element this={line.cells[key] ? 'a' : 'span'} class="c num {c.cls}" class:blank={blank.has(key)} href={line.cells[key] ? href(line.cells[key].check.split('/').slice(0, 2).join('/')) : undefined}>{c.t}</svelte:element>
        {/each}
      </div>
    {/each}
  </div>
{/if}
<Footer text={ranAt ? `Updated ${dur(now - ranAt)} ago` : 'No answer yet'} />

<style>
  .table { max-width: 900px; width: 100%; }
  .r { display: grid; grid-template-columns: 3px minmax(0, 160px) minmax(0, 110px) repeat(var(--cols), minmax(72px, 1fr)); column-gap: var(--s2); align-items: center; min-height: 28px; padding: 0 var(--s4) 0 var(--s2); }
  .heads { font-size: var(--t-micro); color: var(--dim); }
  .n { text-align: right; }
  .rule { align-self: stretch; margin: 3px 0; }
  .nm { display: flex; flex-direction: column; min-width: 0; padding: 2px 0; font-size: var(--t-dense); color: var(--dim); }
  small { font-size: var(--t-micro); line-height: 1.35; }
  .src { min-width: 0; overflow: hidden; white-space: nowrap; text-overflow: ellipsis; font-size: var(--t-micro); color: var(--dim); }
  /* A cell is a link to the row's page: the whole height of its row. */
  .c { align-self: stretch; display: flex; align-items: center; justify-content: flex-end; min-width: 0; white-space: nowrap; font-size: var(--t-dense); color: var(--dim); }
  .table a:focus-visible { outline-offset: -2px; }
  @media (hover: hover) { a.c:hover { background: var(--raised); } }
  .c.late, .late small { color: var(--amber); }
  .c.fault, .fault small { color: var(--red); }
  .c.unknown { color: var(--text); }
  .lost .c { color: var(--dim); }
  .r.late .nm, .r.fault .nm, .r.unknown .nm { color: var(--text); }
  .late .rule { background: var(--amber); }
  .fault .rule { background: var(--red); }
  .r.unknown .rule { background: repeating-linear-gradient(var(--dim) 0 3px, transparent 3px 6px); }
  .r.lost .rule { background: var(--line-strong); }
  .sh { display: none; }
  @media (max-width: 640px) {
    .r { grid-template-columns: 3px minmax(0, 1fr) repeat(var(--shown), minmax(44px, 52px)); column-gap: var(--s1); padding: 0 var(--s3) 0 var(--s1); }
    .src, .lg, .blank { display: none; }
    .sh { display: inline; }
    .c { font-size: var(--t-micro); }
  }
  /* The hairline between rows comes out of the height, so a cell is still 44px. */
  @media (pointer: coarse) { .r:not(.heads) { min-height: calc(var(--tap) + 1px); } }
</style>
