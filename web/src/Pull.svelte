<script>
  import { tick } from 'svelte';
  import { why } from './lib.js';

  // Pull to refresh. On a touch screen, a pull
  // down from the very top of the page shows a pill under the bar that follows the finger and
  // snaps at AT. A release reads the board again and the pill says Updated or Up to date, with
  // the rows whose state changed lit, or says why it could not. Every listener is passive: the
  // browser's own pull is off on those screens (html.ptr-on, app.css).
  //
  // enabled: this screen is one a pull can refresh.
  // refresh: the board's own read; resolves once the answer is what is on screen, rejects if it failed.
  // active: bound; true from the first finger travel to the end of the read, so the interval poll waits.
  let { enabled, refresh, active = $bindable(false) } = $props();

  const SLOP = 8; // px of finger travel before a touch counts as a pull
  const BACK = 24; // px the page may scroll as the finger eases back up before the pull is off
  const PULL = 0.5; // the pill moves this much of the finger's travel
  const AT = 56; // where the pill snaps
  const MAX = 80; // where it stops
  const DONE_MS = 400; // how long the result stays; leaving adds --ease
  const ERR_MS = 3000;
  // A row is named by its link; the state it shows is what a pull compares.
  const ROWS = 'main a[href^="#/row/"]';

  const WORDS = { pull: 'Pull to refresh', armed: 'Release to refresh', load: 'Refreshing…' };
  // The pill: null when away. y is how far it is under the bar; drag, that it follows the finger.
  let pill = $state(null);
  let from = null; // where the finger went down, while it may become or is a pull
  let reading = false; // the read after a release is under way
  let timer = 0;
  let hideTimer = 0;
  let follow = null; // [element, handlers] the touch is heard on
  let alive = true;

  // A box with the caret, an open pop-up: no pull.
  const blocked = () => !!document.activeElement?.matches?.('input, textarea, select, [contenteditable]') || !!document.querySelector('dialog[open]');

  function show(state, words, y, drag = false) {
    clearTimeout(timer);
    clearTimeout(hideTimer);
    pill = { state, words: words || WORDS[state], y, drag, out: false };
  }
  // The pill goes back under the bar; `now` takes it off at once (the screen changed).
  function hide(now = false) {
    clearTimeout(timer);
    if (!pill) return;
    if (now) {
      pill = null;
      return;
    }
    pill = { ...pill, y: 0, drag: false, out: true };
    hideTimer = setTimeout(() => (pill = null), 180);
  }

  const snapshot = () => new Map([...document.querySelectorAll(ROWS)].map((el) => [el.getAttribute('href'), el]));
  const looks = (el) => el.className;

  async function go() {
    const hash = location.hash;
    const before = new Map([...snapshot()].map(([k, el]) => [k, looks(el)]));
    reading = true;
    active = true;
    show('load', '', AT);
    try {
      await refresh();
      await tick();
      if (!alive || hash !== location.hash) return;
      const after = snapshot();
      const changed = [...after].filter(([k, el]) => before.get(k) !== looks(el));
      for (const [, el] of changed) {
        el.classList.add('ptrnew');
        setTimeout(() => el.classList.remove('ptrnew'), 600);
      }
      const same = !changed.length && [...before.keys()].every((k) => after.has(k));
      show('done', same ? 'Up to date' : 'Updated', AT);
      timer = setTimeout(hide, DONE_MS);
    } catch (e) {
      if (!alive || hash !== location.hash) return;
      show('err', `Could not refresh: ${why(String(e?.message ?? e))}.`, AT);
      timer = setTimeout(hide, ERR_MS);
    } finally {
      reading = false;
      active = false;
    }
  }

  // The pull is off: the finger went sideways or back up, the page scrolled, or something took the touch.
  function drop() {
    if (!from) return;
    const was = from.pulling;
    from = null;
    active = reading;
    if (was) hide();
  }

  function move(e) {
    if (!from) return;
    const t = e.touches[0];
    const dx = t.clientX - from.x;
    const dy = t.clientY - from.y;
    // Sliding back up scrolls the page, as it would anywhere: a little is a finger settling, more calls the pull off.
    if (e.touches.length !== 1 || window.scrollY > BACK) return drop();
    if (!from.pulling) {
      if (Math.max(Math.abs(dx), Math.abs(dy)) < SLOP) return;
      if (dy <= Math.abs(dx) || blocked()) {
        from = null;
        return;
      }
      from.pulling = true;
      active = true;
      hide(true); // an earlier result still showing
    }
    const y = Math.min(MAX, Math.max(0, (dy - SLOP) * PULL));
    from.at = y;
    show(y >= AT ? 'armed' : 'pull', '', y, true);
  }

  function end(e) {
    unfollow();
    if (e.type !== 'touchend' || !from?.pulling || from.at < AT || blocked()) return drop();
    from = null;
    window.scrollTo(0, 0); // the few px of easing back
    go();
  }

  function unfollow() {
    if (!follow) return;
    for (const [type, fn] of follow.handlers) follow.el.removeEventListener(type, fn);
    follow = null;
  }

  // The rest of the touch is heard on what it began on, which a redraw under the finger may take off the page.
  function start(e) {
    drop();
    unfollow();
    const on = e.target;
    if (!enabled || e.touches.length !== 1 || reading || window.scrollY > 0 || !matchMedia('(pointer: coarse)').matches || blocked()) return;
    if (!(on === document.body || on === document.documentElement || on.closest?.('main')) || on.closest?.('nav')) return;
    for (let el = on; el && el !== document.body; el = el.parentElement) if (el.scrollTop > 0) return;
    const t = e.touches[0];
    from = { x: t.clientX, y: t.clientY, pulling: false, at: 0 };
    const handlers = [['touchmove', move], ['touchend', end], ['touchcancel', end]];
    for (const [type, fn] of handlers) on.addEventListener(type, fn, { passive: true });
    follow = { el: on, handlers };
  }

  $effect(() => {
    document.addEventListener('touchstart', start, { passive: true });
    const onHash = () => {
      from = null;
      unfollow();
      active = reading;
      hide(true);
    };
    addEventListener('hashchange', onHash);
    return () => {
      alive = false;
      clearTimeout(timer);
      clearTimeout(hideTimer);
      unfollow();
      document.removeEventListener('touchstart', start);
      removeEventListener('hashchange', onHash);
    };
  });

  // The browser's own pull and bounce at the top are off where a pull is ours.
  $effect(() => {
    document.documentElement.classList.toggle('ptr-on', !!enabled);
    return () => document.documentElement.classList.remove('ptr-on');
  });
</script>

{#if pill}
  <div class="ptr" class:drag={pill.drag} class:out={pill.out} data-state={pill.state} role="status" style:--y="{pill.y}px">
    <span class="icon" aria-hidden="true">
      <svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
        {#if pill.state === 'load'}
          <path d="M20 12a8 8 0 1 1-2.34-5.66M20 4v5h-5" />
        {:else if pill.state === 'done'}
          <path d="M20 6.5L9 17.5l-5-5" />
        {:else if pill.state === 'err'}
          <circle cx="12" cy="12" r="9" /><path d="M12 7.5v5.5M12 16.5v.01" />
        {:else}
          <path d="M12 5v14M6 13l6 6 6-6" />
        {/if}
      </svg>
    </span>
    <span class="words">{pill.words}</span>
  </div>
{/if}

<style>
  /* A small pill that comes out from under the mast, --y px of it below the mast's edge. */
  .ptr { position: fixed; z-index: 20; top: calc(env(safe-area-inset-top) + 46px); left: 50%; display: flex; align-items: center; gap: 6px;
    width: max-content; max-width: calc(100vw - 2 * var(--s4)); padding: var(--s2) var(--s3);
    background: var(--raised); color: var(--dim); border: 1px solid var(--line-strong); border-radius: var(--r-l); box-shadow: var(--shadow);
    font-size: var(--t-body); font-weight: 500; line-height: 1.35; pointer-events: none;
    transform: translate(-50%, calc(var(--y, 0px) - 100%)); }
  .ptr.out { opacity: 0; }
  .icon { display: flex; flex: none; }
  .ptr[data-state='armed'] { background: var(--accent-tint); color: var(--accent-text); border-color: var(--accent); }
  .ptr[data-state='armed'] .icon { transform: rotate(180deg); }
  .ptr[data-state='load'] { color: var(--text); }
  .ptr[data-state='done'] { background: var(--green-tint); color: var(--green); border-color: var(--green-edge); }
  .ptr[data-state='err'] { background: var(--red-tint); color: var(--red); border-color: var(--red-edge); }

  /* The cockpit's nothing-animates rule (app.css) has this one exception: the pull
     follows the finger and the pill moves, snaps, and turns while it reads (live activity). It stays
     off for people who ask for less motion, and the pill then only changes state. */
  @media (prefers-reduced-motion: no-preference) {
    .ptr { transition: transform var(--ease), opacity var(--ease), background-color var(--fast), color var(--fast), border-color var(--fast) !important; }
    .ptr.drag { transition: background-color var(--fast), color var(--fast), border-color var(--fast) !important; }
    .ptr[data-state='armed'] .icon { animation: snap var(--ease) !important; }
    .ptr[data-state='done'] .icon { animation: snap var(--ease) !important; }
    .ptr[data-state='load'] .icon { animation: turn .9s linear infinite !important; }
  }
  @media (prefers-reduced-motion: reduce) {
    .ptr { transform: translate(-50%, var(--s2)); }
  }
  @keyframes snap { 50% { scale: 1.35; } }
  @keyframes turn { to { transform: rotate(360deg); } }
</style>
