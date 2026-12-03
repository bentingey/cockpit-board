<script>
  import { dur, clock } from './lib.js';

  let { board, lost, stalled = false, updating = false, reconnecting = false, failed = false, lastOk, ranAt, now, tab, phone } = $props();

  let badge = $derived.by(() => {
    if (stalled) return { cls: 'UNKNOWN', text: `Stalled ${dur(now - ranAt)}` };
    if (lost) return { cls: 'UNKNOWN', text: lastOk ? `No signal ${dur(now - lastOk)}` : failed ? 'No signal' : 'Connecting…' };
    if (updating) return { cls: 'UNKNOWN', text: 'Updating' };
    if (reconnecting) return { cls: 'UNKNOWN', text: 'Reconnecting' };
    const c = board.counts;
    switch (board.state) {
      case 'GO': return { cls: 'GO', text: 'All go' };
      case 'FAULT': return { cls: 'FAULT', text: `${c.FAULT} fault` };
      case 'HOLD': return { cls: 'HOLD', text: `${c.HOLD} hold` };
    }
    return { cls: 'UNKNOWN', text: `${c.UNKNOWN} unknown` };
  });
</script>

<div class="mast">
  <h1>Cockpit</h1>
  <nav>
    <a class:on={tab === 'board'} href="#/">Board</a>
    <a class:on={tab === 'backups'} href="#/backups">Backups</a>
    <a class:on={tab === 'services'} href="#/services">Services{#if board?.no_row}<b class="num">{board.no_row}</b>{/if}</a>
  </nav>
  <span class="grow"></span>
  {#if !phone}<span class="clock num">{clock(now)}</span>{/if}
  <span class="badge num {badge.cls}">{badge.text}</span>
</div>

<style>
  .mast { display: flex; align-items: center; gap: var(--s3); min-height: 46px; border-bottom: 1px solid var(--line); }
  h1 { margin: 0; font-size: var(--t-title); font-weight: 600; }
  nav { display: flex; align-self: stretch; margin-left: var(--s4); }
  nav a { display: flex; align-items: center; justify-content: center; min-width: var(--tap); padding: 0 var(--s3); border-bottom: 2px solid transparent; font-weight: 500; color: var(--dim); }
  nav a:focus-visible { outline-offset: -2px; }
  nav a.on { color: var(--text); border-bottom-color: var(--accent); }
  nav b { margin-left: 6px; padding: 0 6px; border-radius: 999px; background: var(--amber-tint); color: var(--amber); font-size: var(--t-micro); font-weight: 700; }
  .grow { flex: 1; }
  .clock { font-size: var(--t-micro); color: var(--dim); }
  /* On a phone the three sections are a bar along the bottom, in reach of a thumb. */
  @media (max-width: 640px) {
    nav { position: fixed; z-index: 10; left: 0; right: 0; bottom: 0; margin: 0; background: var(--bg); border-top: 1px solid var(--line); padding: 0 env(safe-area-inset-right) env(safe-area-inset-bottom) env(safe-area-inset-left); }
    nav a { flex: 1; height: var(--tap); }
  }
</style>
