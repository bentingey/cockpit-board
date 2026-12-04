// The board's extension points, empty. A fork that adds its own parts to the page puts them in
// web/overlay/index.js, which `$overlay` resolves to when it exists (vite.config.js); otherwise it
// is this file, and every hook is off. docs/design.md, "Extending the cockpit", lists the fields:
//
//   labels          { NAME: 'how it is said' }: names label() can't sentence-case right
//   words           { lowercase: 'Written' }: a word label() writes its own way inside any name
//   actionTitle     the tooltip on a row's action button (default: "Opens <its link>")
//   listTitles      { 'fact.target': 'Heading' }: the heading over a check's list on the row page
//   backupColumns   [[key, label, short label], ...]: the BACKUPS page's columns
//   groups(groups)  the groups the board draws as rows, given the default list
//   gauges(row, open) a row's gauges, or undefined for the default (open: the machines' fold is open)
//   hideValue(row)  true to leave a row's value out of its line (a panel shows it instead)
//   Panels          a component drawn above the rows (below them on a phone with a problem):
//                   props board, lost, now, phone
//   ProblemActions  a component for a problem panel's buttons, beside DISMISS (p: the problem), and
//                   once above the list (p: null): props p, problems, all, extra (the board's extra), now, refresh
//
// Overlay code that imports src/lib.js must not call it at module top level: lib.js imports
// $overlay, so the two load as a cycle.
export default {};
