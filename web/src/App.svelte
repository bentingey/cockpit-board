<script>
  import Mast from './Mast.svelte';
  import Board from './Board.svelte';
  import Backups from './Backups.svelte';
  import Services from './Services.svelte';
  import Detail from './Detail.svelte';
  import Problems from './Problems.svelte';
  import Pull from './Pull.svelte';
  import { until, why, cycleAge, setZone } from './lib.js';

  const POLL = 4000;
  // Past QUIET without a good answer the board stays as last drawn and says it is
  // reconnecting: a restart or a dropped connection is not a problem. Past LOST the page
  // stops vouching for anything it shows. LOST outlasts a restart many times over and is
  // under the engine's own staleness limit (3 cycles of 30 s).
  const QUIET = 3 * POLL;
  const LOST = 60000;
  // An answer is only as fresh as the cycle behind it: this many intervals without one and
  // the cockpit has stopped looking, however well it answers.
  const STALLED = 3;

  let board = $state(null);
  let lastOk = $state(0);
  // The board's ETag, sent back so an unchanged board comes as a 304, and when the cockpit answered
  // (its Date header, in ms) for the stall check: a 304 leaves `board.generated_at` as it was.
  let etag = '';
  let answeredAt = $state(0);
  // Polls can land out of order: the newest one applied, by the order they were sent.
  let sent = 0;
  let applied = 0;
  let refused = $state('');
  let error = $state(''); // why the last poll failed
  let now = $state(Date.now());
  let route = $state(location.hash);
  let phone = $state(false);
  // When the page comes back to the front (iOS freezes timers in the background) its last
  // answer is old, but that is not the cockpit going quiet: poll at once and, for a few
  // seconds, keep the last board drawn with an UPDATING badge instead of greying it.
  const GRACE = 5000;
  let resumedAt = $state(0);

  // strict: a pull to refresh, which has to know the read failed (it resolves once the answer is applied).
  async function poll(strict = false) {
    const n = ++sent;
    const had = board ? etag : '';
    try {
      // A request that hangs is a failure too, so the page can say so.
      const r = await fetch('/api/board', {
        cache: 'no-store',
        signal: AbortSignal.timeout(10000),
        headers: had ? { 'If-None-Match': had } : {},
      });
      if (r.status === 304) {
        if (n < applied) return true;
        // Not changed since the board held: the answer is only newer. A tag that no longer matches
        // the board (a read that overtook another) waits for the next poll.
        if (had !== etag) return true;
        applied = n;
        answeredAt = Date.parse(r.headers.get('Date')) || answeredAt + (Date.now() - lastOk);
        lastOk = Date.now();
        refused = '';
        error = '';
        return true;
      }
      if (r.status !== 403 && !r.ok) throw new Error(`${r.status}`);
      const body = r.status === 403 ? await r.text() : await r.json();
      if (n < applied) return true;
      applied = n;
      if (r.status === 403) {
        refused = body;
        return true;
      }
      setZone(body.timezone);
      board = body;
      etag = r.headers.get('ETag') || '';
      answeredAt = Date.parse(r.headers.get('Date')) || Date.parse(body.generated_at);
      lastOk = Date.now();
      refused = '';
      error = '';
      return true;
    } catch (e) {
      if (n < applied) return true;
      // Leave the last board up; `reconnecting` and then `lost` below mark it.
      error = String(e.message || e);
      if (strict) throw e;
    }
  }
  // The interval poll waits out a pull: nothing changes under the finger, and the pull's own read is not overtaken.
  let pulling = $state(false);

  $effect(() => {
    poll();
    const p = setInterval(() => !pulling && poll(), POLL);
    const c = setInterval(() => (now = Date.now()), 1000);
    const onHash = () => (route = location.hash);
    const resume = () => {
      resumedAt = Date.now();
      now = resumedAt;
      poll();
    };
    const onVisible = () => document.visibilityState === 'visible' && resume();
    document.addEventListener('visibilitychange', onVisible);
    addEventListener('pageshow', resume);
    addEventListener('online', resume);
    addEventListener('hashchange', onHash);
    const mq = matchMedia('(max-width: 640px)');
    phone = mq.matches;
    const onMq = () => (phone = mq.matches);
    mq.addEventListener('change', onMq);
    return () => {
      clearInterval(p);
      clearInterval(c);
      removeEventListener('hashchange', onHash);
      document.removeEventListener('visibilitychange', onVisible);
      removeEventListener('pageshow', resume);
      removeEventListener('online', resume);
      mq.removeEventListener('change', onMq);
    };
  });

  let quiet = $derived(now - lastOk > QUIET);
  let updating = $derived(!!board && quiet && resumedAt > 0 && now - resumedAt < GRACE);
  let silent = $derived(!board || (now - lastOk > LOST && !updating));
  let age = $derived(board ? cycleAge(board, answeredAt) : 0);
  let stalled = $derived(!silent && age > STALLED * board.interval_seconds * 1000);
  let lost = $derived(silent || stalled);
  let reconnecting = $derived(quiet && !lost && !updating);
  // When the cycle behind what is drawn ran, on this device's clock.
  let ranAt = $derived(lastOk && lastOk - age);
  let page = $derived.by(() => {
    if (route.startsWith('#/row/')) return { name: 'row', id: decodeURIComponent(route.slice(6)) };
    if (route.startsWith('#/ack/')) return { name: 'ack', id: decodeURIComponent(route.slice(6)) };
    if (route === '#/backups') return { name: 'backups' };
    if (route === '#/services') return { name: 'services' };
    return { name: 'board' };
  });
  // The phone alert's Dismiss button lands here: that one panel, with its DISMISS button.
  let acking = $derived(page.name === 'ack' ? (board?.problems ?? []).filter((p) => p.row === page.id) : []);
  // Its problem is covered by a window: neither open nor over.
  let held = $derived(page.name === 'ack' ? (board?.groups ?? []).flatMap((g) => g.rows).find((r) => r.id === page.id)?.maintenance : '');
  let gone = $derived(page.name === 'ack' && (board?.dismissed ?? []).some((p) => p.row === page.id));
</script>

{#if refused}
  <main class="refused">
    <h1>Cockpit</h1>
    <pre>{refused}</pre>
  </main>
{:else if page.name === 'row'}
  <Detail id={page.id} {now} />
{:else}
  <Pull enabled={phone && (page.name === 'board' || page.name === 'backups' || page.name === 'ack')} refresh={() => poll(true)} bind:active={pulling} />
  <main class:phone>
    <Mast {board} {lost} {stalled} {updating} {reconnecting} failed={!!error} {lastOk} {ranAt} {now} {phone} tab={page.name === 'ack' ? 'board' : page.name} />
    <!-- With no board yet there is nothing to keep drawn: say what went wrong. SERVICES says its own. -->
    {#if !board && error && page.name !== 'services'}
      <p class="banner">Could not load the board: {why(error)}. <button class="btn" type="button" onclick={() => poll()}>Try again</button></p>
    {/if}
    {#if page.name === 'backups'}
      <Backups {board} {lost} {ranAt} {now} />
    {:else if page.name === 'services'}
      <Services {now} {board} {phone} />
    {:else if page.name === 'ack'}
      {#if acking.length}
        <Problems problems={acking} groups={board?.groups} extra={board?.extra} {now} refresh={poll} />
      {:else if held}
        <p class="gone">In maintenance until {until(Date.parse(held), now)}. <a href="#/">Back to board</a></p>
      {:else if gone}
        <p class="gone">Dismissed. It comes back if the problem changes. <a href="#/">Back to board</a></p>
      {:else if board}
        <p class="gone">That problem is over. <a href="#/">Back to board</a></p>
      {/if}
    {:else}
      <Board {board} {lost} {ranAt} {now} {phone} refresh={poll} />
    {/if}
  </main>
{/if}

<style>
  main { max-width: 1280px; margin: 0 auto; min-height: 100dvh; display: flex; flex-direction: column; gap: var(--s4);
    padding: env(safe-area-inset-top) max(var(--s5), env(safe-area-inset-right)) var(--s4) max(var(--s5), env(safe-area-inset-left)); }
  /* The bottom padding clears the tab bar. */
  main.phone { padding-left: max(var(--s4), env(safe-area-inset-left)); padding-right: max(var(--s4), env(safe-area-inset-right));
    padding-bottom: calc(var(--tap) + env(safe-area-inset-bottom) + var(--s4)); }
  /* A narrow desktop window (one column): less air, so the board fits its height. */
  @media (min-width: 641px) and (max-width: 1100px) { main { padding-bottom: var(--s2); gap: var(--s2); } }
  .gone { color: var(--dim); }
  .gone a { display: inline-block; margin-left: var(--s2); padding: var(--s3) 0; color: var(--accent-text); font-weight: 500; }
  .refused { padding: var(--s5) var(--s4); max-width: 760px; }
  h1 { margin: 0 0 var(--s4); font-size: var(--t-title); font-weight: 600; }
  pre { font: inherit; color: var(--dim); white-space: pre-wrap; }
</style>
