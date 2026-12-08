<script>
  import { ago, exact, until, label, WORD, apiPath, why } from './lib.js';
  import overlay from '$overlay';

  let { problems, groups = [], dismissed = [], maintenance = [], extra, all = false, now, refresh } = $props();

  let busy = $state('');
  let failed = $state({ row: '', text: '' });

  // Dismiss takes a panel off the board and silences its phone alerts until the problem
  // changes or the row recovers; Restore puts it back. The header is what tells the
  // cockpit the request came from this page.
  async function send(verb, row) {
    busy = row;
    failed = { row: '', text: '' };
    try {
      const r = await fetch(`/api/${verb}/${apiPath(row)}`, { method: 'POST', headers: { 'X-Cockpit': '1' } });
      if (!r.ok) throw new Error(`${r.status}`);
      refresh?.();
    } catch (e) {
      failed = { row, text: `Could not ${verb}: ${why(e.message)}.` };
    } finally {
      busy = '';
    }
  }

  // Details: each failing check in plain words and when the problem started, under the body,
  // which stays (it says what the checks do not: how long it has been down, when it tries next).
  // Under them, closed, the agent brief (the technical write-up an agent gets): each check's raw error
  // and value, the logs to look at, recent changes. Copy puts the brief on the clipboard.
  let details = $state({}); // row -> true while open
  let briefs = $state({}); // row -> { text, error } while open; both '' while loading
  let copied = $state('');

  // Every check on the board by id; a row of one check is that check.
  let checks = $derived(new Map(groups.flatMap((g) => g.rows).flatMap((r) => r.parts ?? [r]).map((c) => [c.id, c])));

  function toggle(row) {
    if (details[row]) {
      delete details[row];
      delete briefs[row];
    } else {
      details[row] = true;
    }
  }

  // On the board a problem's second line shows only while it fits on one line; longer, it waits
  // behind Details. Measured, since what fits depends on the card's width; a
  // hidden line keeps its width, so a wider window can bring it back.
  let long = $state({}); // row -> true while its body runs past one line
  function measure(el, arg) {
    let row = arg[0];
    const check = () => {
      const cs = getComputedStyle(el);
      const line = parseFloat(cs.lineHeight) || parseFloat(cs.fontSize) * 1.5;
      long[row] = el.scrollHeight > line * 1.5;
    };
    const ro = new ResizeObserver(check);
    ro.observe(el);
    check();
    return {
      update(a) {
        row = a[0];
        check();
      },
      destroy: () => ro.disconnect(),
    };
  }

  async function toggleBrief(row) {
    if (briefs[row]) {
      delete briefs[row];
      return;
    }
    briefs[row] = { text: '', error: '' };
    const b = briefs[row];
    try {
      const r = await fetch(`/api/brief/${apiPath(row)}`, { cache: 'no-store' });
      if (!r.ok) throw new Error(`${r.status}`);
      b.text = await r.text();
    } catch (e) {
      b.error = `Could not load the brief: ${why(e.message)}.`;
    }
  }

  async function copy(row) {
    try {
      await navigator.clipboard.writeText(briefs[row].text);
      copied = row;
      setTimeout(() => (copied = ''), 2000);
    } catch {
      copied = '';
    }
  }

</script>

{#snippet chevron(open)}
  <svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d={open ? 'M6 15l6-6 6 6' : 'M6 9l6 6 6-6'} /></svg>
{/snippet}

<div class="probs">
  <!-- An overlay's buttons: once for the whole list, and on each panel beside DISMISS. -->
  {#if overlay.ProblemActions}<overlay.ProblemActions p={null} {problems} {all} {extra} {now} {refresh} />{/if}
  {#each problems as p (p.row)}
    {@const at = Date.parse(p.at || p.since)}
    <div class="prob {p.state}" role="status">
      <div class="top">
        <span class="badge {p.state}">{WORD[p.state]}</span>
        <span class="name">{label(p.name)}{p.checks?.length > 1 ? ` · ${p.checks.length} checks` : ''}</span>
        <span class="when num" title={exact(at)}>{ago(now - at, now)}</span>
      </div>
      <div class="head">{p.head}</div>
      {#if p.body}<div class="body" class:hid={all && long[p.row] && !details[p.row]} use:measure={[p.row, p.body]}>{p.body}</div>{/if}
      <div class="foot">
        <button class="btn ghost more" type="button" aria-expanded={!!details[p.row]} onclick={() => toggle(p.row)}>
          Details
          {@render chevron(details[p.row])}
        </button>
        <div class="side">
          {#if overlay.ProblemActions}<overlay.ProblemActions {p} {problems} {all} {extra} {now} {refresh} />{/if}
          <button class="btn" type="button" disabled={busy === p.row} onclick={() => send('dismiss', p.row)}>{failed.row === p.row ? 'Try again' : 'Dismiss'}</button>
        </div>
      </div>
      {#if failed.row === p.row}<p class="banner" role="alert">{failed.text}</p>{/if}
      {#if details[p.row]}
        {@const b = briefs[p.row]}
        <div class="sum">
          <ul>
            {#each p.checks as id (id)}
              {@const c = checks.get(id)}
              {#if c}
                {@const said = c.detail || c.value}
                <li><span>{c.name === p.name ? label(c.name) : c.name}</span> · <span class="st {c.state}">{WORD[c.state]}</span>{said ? ` · ${said}` : ''}</li>
              {/if}
            {/each}
          </ul>
          <div class="since num">Started {exact(Date.parse(p.since))}</div>
          <div class="fold">
            <button class="btn ghost more" type="button" aria-expanded={!!b} onclick={() => toggleBrief(p.row)}>
              Agent brief
              {@render chevron(b)}
            </button>
            {#if b?.text}<button class="btn ghost" type="button" onclick={() => copy(p.row)}>{copied === p.row ? 'Copied' : 'Copy'}</button>{/if}
          </div>
          {#if b}
            {#if b.error}<div class="since">{b.error}</div>{:else}<pre>{b.text || 'Loading…'}</pre>{/if}
          {/if}
        </div>
      {/if}
    </div>
  {/each}
  {#each maintenance as p (p.row)}
    <div class="dis">
      <span class="what title">Maintenance until {until(Date.parse(p.until), now)} · {label(p.name)}: {p.head}</span>
    </div>
  {/each}
  {#each dismissed as p (p.row)}
    <div class="dis">
      <span class="what title">Dismissed · {label(p.name)}: {p.head}</span>
      <button class="btn ghost" type="button" disabled={busy === p.row} onclick={() => send('restore', p.row)}>{failed.row === p.row ? 'Try again' : 'Restore'}</button>
    </div>
    {#if failed.row === p.row}<p class="banner" role="alert">{failed.text}</p>{/if}
  {/each}
</div>


<style>
  .probs { display: flex; flex-direction: column; gap: var(--s2); }
  /* A card with its status badge; the outline takes the state's edge colour. */
  .prob { display: flex; flex-direction: column; gap: var(--s1); min-width: 0; padding: var(--s3); background: var(--panel); border: 1px solid var(--line-strong); border-radius: var(--r-m); }
  .prob.HOLD { border-color: var(--amber-edge); }
  .prob.FAULT { border-color: var(--red-edge); }
  .top { display: flex; align-items: center; gap: var(--s2); min-width: 0; }
  .name { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-size: var(--t-micro); color: var(--dim); }
  .when { font-size: var(--t-micro); color: var(--dim); white-space: nowrap; }
  .head { font-weight: 600; line-height: 1.45; overflow-wrap: anywhere; }
  .body { color: var(--dim); overflow-wrap: anywhere; }
  .body.hid { height: 0; margin-top: calc(-1 * var(--s1)); overflow: hidden; visibility: hidden; }
  .foot { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: var(--s1) var(--s4); margin-top: var(--s1); }
  /* The ghost buttons' words line up with the text above them. */
  .more { margin-left: calc(-1 * var(--s3)); }
  .sum { display: flex; flex-direction: column; gap: var(--s1); min-width: 0; margin-top: var(--s1); padding-top: var(--s2); border-top: 1px solid var(--line); }
  ul { display: flex; flex-direction: column; gap: var(--s1); margin: 0; padding: 0; list-style: none; color: var(--dim); }
  /* The whole reason: a phone can't open a tooltip. */
  li { line-height: 1.35; overflow-wrap: anywhere; }
  li span:first-child { color: var(--text); }
  .st.HOLD { color: var(--amber); }
  .st.FAULT { color: var(--red); }
  .st.UNKNOWN { color: var(--text); }
  .since { font-size: var(--t-micro); color: var(--dim); }
  .fold { display: flex; flex-wrap: wrap; align-items: center; gap: var(--s1) var(--s4); }
  .side { display: flex; align-items: center; gap: var(--s2); margin-left: auto; }
  pre { margin: var(--s1) 0 0; padding: var(--s3); max-height: 420px; overflow: auto; font: var(--t-micro)/1.55 var(--mono); color: var(--dim); white-space: pre-wrap; overflow-wrap: anywhere; background: var(--bg); border-radius: var(--r-s); }
  .dis { display: flex; align-items: center; gap: var(--s3); }
  /* Wide: Details and the buttons sit on the title's row, so a card is two rows. */
  @media (min-width: 1000px) {
    .prob { display: grid; grid-template-columns: minmax(0, 1fr) auto; gap: var(--s1) var(--s4); align-items: center; }
    .top, .body, .banner, .sum { grid-column: 1 / -1; }
    .foot { grid-column: 2; grid-row: 2; flex-wrap: nowrap; margin-top: 0; }
    .foot .more { margin-left: 0; }
  }
  .dis .what { flex: 1; min-width: 0; color: var(--dim); }

  @media (max-width: 640px) {
    pre { max-height: 360px; }
  }
</style>
