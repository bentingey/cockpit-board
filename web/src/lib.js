// Formatting shared by the board and the detail view.
import overlay from '$overlay';

export const SEVERITY = { GO: 0, HOLD: 1, UNKNOWN: 2, FAULT: 3 };

// "3d04h", "11h05m", "41m", "9s": the two largest units, as the Go side prints them.
export function dur(ms) {
  const s = Math.max(0, Math.floor(ms / 1000));
  const d = Math.floor(s / 86400), h = Math.floor((s % 86400) / 3600), m = Math.floor((s % 3600) / 60);
  const pad = (n) => String(n).padStart(2, '0');
  if (d > 0) return h ? `${d}d${pad(h)}h` : `${d}d`;
  if (h > 0) return m ? `${h}h${pad(m)}m` : `${h}h`;
  if (m > 0) return `${m}m`;
  return `${s}s`;
}

// How old the cockpit's last cycle was when it answered, both times by its own clock. `at` is when
// it answered (the response's Date, which a 304 carries too), the board's generated_at when omitted.
// 0 before the first cycle.
export const cycleAge = (board, at = Date.parse(board.generated_at)) => (board.cycled_at ? Math.max(0, at - Date.parse(board.cycled_at)) : 0);

// The page's clocks run in the board's zone (checks.yaml's timezone, which the board sends),
// the browser's own zone until the first board arrives.
let clockFmt, zoneFmt, dayFmt;
export function setZone(tz) {
  if (!tz || clockFmt?.resolvedOptions().timeZone === tz) return;
  try {
    clockFmt = new Intl.DateTimeFormat('en-US', { timeZone: tz, hour: 'numeric', minute: '2-digit' });
  } catch {
    return; // a zone this browser doesn't know: keep the last
  }
  zoneFmt = new Intl.DateTimeFormat('en-US', { timeZone: tz, hour: 'numeric', minute: '2-digit', timeZoneName: 'short' });
  dayFmt = new Intl.DateTimeFormat('en-US', { timeZone: tz, month: 'short', day: 'numeric' });
}
setZone(new Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC');

// "9:59 AM", "Nov 16", and the exact time for a title: "Nov 16, 9:59 AM UTC" (the zone's short name).
export const hm = (t) => clockFmt.format(t);
export const clock = (t) => zoneFmt.format(t);
export const day = (t) => dayFmt.format(t);
export const exact = (t) => `${day(t)}, ${clock(t)}`;
// When something ends: the time, with the date if that isn't today.
export const until = (t, now) => (day(t) === day(now) ? clock(t) : exact(t));

// How long ago: "just now", "37m ago", "5h ago", "3d ago" for a week, then the date.
export function ago(ms, now = Date.now()) {
  const m = Math.floor(ms / 60000);
  if (m < 1) return 'just now';
  if (m < 60) return `${m}m ago`;
  if (m < 1440) return `${Math.floor(m / 60)}h ago`;
  if (m < 7 * 1440) return `${Math.floor(m / 1440)}d ago`;
  return day(now - ms);
}

// checks.yaml names rows and servers in capitals; the board says them as words.
// Names that don't read right in sentence case go here as they should be said; an overlay adds
// its own (labels), and words it writes its own way inside any name (words).
const NAMES = {
  NAS: 'NAS', TLS: 'TLS', DNS: 'DNS',
};
export function label(name) {
  const said = overlay.labels?.[name] ?? NAMES[name];
  if (said) return said;
  let s = name.toLowerCase();
  for (const [word, as] of Object.entries(overlay.words ?? {})) s = s.replaceAll(word, as);
  return s.charAt(0).toUpperCase() + s.slice(1);
}

// A fact that is a "last OK" time shows its age as "11h ago" in the since slot.
export const isAge = (row) => row.kind === 'fact' && row.target.endsWith('.last_ok');

// The state a row is drawn in: its own, or OFF, ASLEEP and MAINT (under planned
// maintenance), which leave the roll-up. A dismissed row leaves it too and is drawn GO; its value slot says DISMISSED and its
// since slot keeps the real state.
export const drawn = (row) => (row.asleep ? 'ASLEEP' : row.off ? 'OFF' : row.maintenance ? 'MAINT' : row.dismissed ? 'GO' : row.state);

// A row shows a number only when the number tells you something. Blank beats OK.
export function value(row) {
  if (isAge(row) || !/^-?\d/.test(row.value || '')) return '';
  return row.value;
}

// The board's value slot. A count of 0 says nothing, and a quiet row keeps its number
// (DISK's percentage) until it stops being GO. The detail view shows value() regardless.
export function shown(row) {
  if (row.asleep) return 'Asleep';
  if (row.maintenance) return MAINT;
  if (row.dismissed) return 'Dismissed';
  const v = value(row);
  if (v === '0' || (row.quiet && row.state === 'GO')) return '';
  return v;
}

// What a healthy row says under its name, if checks.yaml asks for it (note: true): the
// machine's own note, such as which devices are offline or what waits for an update.
export function note(row) {
  if (!row.note || row.state !== 'GO' || row.off) return '';
  return row.detail || '';
}

// The sixth slot: how long the row has been in its state, said the short way.
export function since(row, now) {
  const age = dur(now - Date.parse(row.since));
  if (row.asleep) return age;
  if (row.off) return 'Off';
  if (row.maintenance) return age;
  switch (row.state) {
    case 'FAULT': return `Down ${age}`;
    case 'HOLD': return isAge(row) ? `Late ${row.value}` : `Hold ${age}`;
    case 'UNKNOWN': return row.detail.startsWith('stale') ? `Stale ${age}` : 'No data';
  }
  return isAge(row) ? `${row.value} ago` : `T+${age}`;
}

// A GO row's since slot is only how long it has been up ("T+1d13h"). The home page leaves that
// out; the detail view keeps it. Problems, ages and asleep or off rows keep theirs.
export const uptime = (row) => row.state === 'GO' && !row.asleep && !row.off && !row.maintenance && !isAge(row);

// "Maintenance" where there is room; the value slots and cells are too narrow for it.
export const MAINT = 'Maint';

// The states as the page says them.
export const WORD = { GO: 'Go', HOLD: 'Hold', FAULT: 'Fault', UNKNOWN: 'Unknown', OFF: 'Off', ASLEEP: 'Asleep', MAINT: 'Maintenance' };

// Why a fetch failed, from its error: a status the server answered with, or nothing at all.
export const why = (e) => (/^\d/.test(e) ? `the server answered ${e}` : 'the server did not answer');

export const href = (id) => `#/row/${encodeURIComponent(id)}`;

// A row's terminal action, offered while the row is HOLD or FAULT: the link the machine
// it's read on opens (cockpit-run://<action>; you supply the handler, docs/design.md), and
// the button's words.
export function action(row) {
  if (!row.action || (row.state !== 'HOLD' && row.state !== 'FAULT')) return null;
  const href = `cockpit-run://${row.action}`;
  return { href, text: label(row.action.replaceAll('-', ' ').toUpperCase()), title: overlay.actionTitle ?? `Opens ${href}` };
}

// The API's path for a row: group/name, each part escaped.
export function apiPath(id) {
  const [group, ...name] = id.split('/');
  return `${encodeURIComponent(group)}/${encodeURIComponent(name.join('/'))}`;
}
