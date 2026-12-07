// Lets `node --test` import src/lib.js: Vite's `$overlay` alias is, here, always the core's empty
// src/overlay.js, so the tests see the generic page whatever overlay a fork has.
import { register } from "node:module";
register("./overlay-hook.mjs", import.meta.url);
