// JetBrains Mono is only for the figures in the rows' fixed columns; words are Inter.
import '@fontsource/jetbrains-mono/400.css';
import '@fontsource/jetbrains-mono/500.css';
// tokens.css and base.css are the shared base styles. app.css comes after them.
import './tokens.css';
import './base.css';
import './app.css';
import { mount } from 'svelte';
import App from './App.svelte';

mount(App, { target: document.getElementById('app') });
