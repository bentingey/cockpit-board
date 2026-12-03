<script>
  // The meters under a machine's row: how each reading stands against its bands. A tap (or a
  // hover) says where the bands are, so a number never has to be known by heart.
  let { gauges } = $props();

  let open = $state('');
  let said = $derived(gauges.find((g) => g.name === open));

  const WORD = { high: 'High', critical: 'Critical' };
  // A number with its unit: "74 °C", "41%", a bare load "0.33".
  const withUnit = (v, g) => (g.unit === 'C' ? `${v} °C` : `${v}${g.unit}`);
  const read = (g) => withUnit(g.unit ? Math.round(g.value) : g.value.toFixed(2), g);
  const share = (v, g) => `${Math.min(100, Math.max(0, (v / g.max) * 100))}%`;
  // On the meter a temperature is its chip, "CPU" or "GPU": the °C says it is a temperature. Its
  // title and the line a tap opens keep the whole name.
  const short = (g) => (g.unit === 'C' ? g.name.replace(/ temp$/, '') : g.name);

  function says(g) {
    if (g.value == null) return `${g.name}: no data, ${g.why}`;
    // A meter without bands: its reading and note only.
    if (g.high == null) return [`${g.name} ${read(g)}`, g.note].filter(Boolean).join(' · ');
    const normal = `normal under ${withUnit(g.high, g)}`;
    const critical = `critical from ${withUnit(g.critical, g)}`;
    const bands = { normal, high: `high: ${normal}, ${critical}`, critical: `${critical}, ${normal}` }[g.band];
    return [`${g.name} ${read(g)}, ${bands}`, g.note].filter(Boolean).join(' · ');
  }
</script>

<div class="gauges">
  {#each gauges as g (g.name)}
    {@const none = g.value == null}
    <button type="button" class="g {none ? 'none' : g.band}" aria-expanded={open === g.name} aria-label={says(g)} title={says(g)} onclick={() => (open = open === g.name ? '' : g.name)}>
      <span class="top">
        <span class="glabel">{short(g)}</span>
        <span class="reading">
          <span class="gval">{none ? 'No data' : read(g)}</span>
          {#if WORD[g.band]}<span class="word">{WORD[g.band]}</span>{/if}
        </span>
      </span>
      <span class="meter">
        {#if !none}
          <i style:width={share(g.value, g)}></i>
          {#if g.high != null}<b style:left={share(g.high, g)}></b>{/if}
        {/if}
      </span>
    </button>
  {/each}
  {#if said}<p class="say">{says(said)}</p>{/if}
</div>

<style>
  /* Six fixed columns, so a reading sits under the same one on every machine. The first lines
     up with the row's name. */
  .gauges { display: grid; grid-template-columns: repeat(6, minmax(0, 1fr)); gap: 0 var(--s3); padding: 0 var(--s2) var(--s1) calc(var(--s2) * 2 + 3px); }
  .g { display: flex; flex-direction: column; justify-content: space-between; gap: 2px; min-width: 0; padding: 2px 0; border: 0; border-radius: var(--r-s); background: none; text-align: left; cursor: pointer; }
  .g:focus-visible { outline-offset: -2px; }
  @media (hover: hover) { .g:hover { background: var(--raised); } }
  .top { display: flex; flex-direction: column; }
  .glabel, .reading { font-size: var(--t-micro); line-height: 1.35; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .glabel { color: var(--dim); }
  /* At 320px a long critical reading puts its word on a second line. */
  .reading { display: flex; flex-wrap: wrap; align-items: baseline; column-gap: var(--s1); color: var(--text); }
  .gval { font-family: var(--mono); }
  .word { font-weight: 600; }

  /* No colour while a reading is normal: grey fill, and a tick where "high" starts. */
  .meter { position: relative; display: block; height: 4px; background: var(--line); }
  .meter i { display: block; height: 100%; background: var(--dim); }
  .meter b { position: absolute; top: 0; bottom: 0; width: 1px; background: var(--faint); }
  .high .reading { color: var(--amber); }
  .high .meter i { background: var(--amber); }
  .critical .reading { color: var(--red); }
  .critical .meter i { background: var(--red); }
  /* No reading looks like UNKNOWN does: a broken line, never an empty or full meter. */
  .none .reading { color: var(--dim); }
  .none .meter { background: repeating-linear-gradient(90deg, var(--line-strong) 0 3px, transparent 3px 6px); }

  .say { grid-column: 1 / -1; margin: 0; padding: 2px 0; font-size: var(--t-micro); color: var(--text); }

  /* The one-column desktop window: cells are wide enough for one line each, and it has to fit
     its height. */
  @media (min-width: 641px) and (max-width: 1100px) {
    .top { flex-direction: row; justify-content: space-between; gap: var(--s1); }
    .glabel { flex: 0 1 auto; min-width: 0; }
    .reading { flex: none; }
  }
  @media (max-width: 640px) { .gauges { grid-template-columns: repeat(3, minmax(0, 1fr)); gap: var(--s1) var(--s3); } }
  @media (pointer: coarse) { .g { min-height: var(--tap); } }
</style>
