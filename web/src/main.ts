import { mount } from 'svelte';
import './app.css';
import App from './App.svelte';
import { registerShellWorker } from './lib/offline.mjs';

const shell = registerShellWorker({ production: import.meta.env.PROD, win: window });

const target = document.getElementById('app');
if (target) {
  mount(App, { target, props: { shell } });
}
