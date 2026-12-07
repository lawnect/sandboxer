import { mount } from 'svelte';
import './app.css';
import App from './App.svelte';
const scheme = matchMedia('(prefers-color-scheme: dark)');
function theme() { document.documentElement.classList.toggle('dark', scheme.matches); }
theme();
scheme.addEventListener('change', theme);
mount(App, {target: document.querySelector('#app')!});
