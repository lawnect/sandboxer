import { mount } from 'svelte';
import { applyTheme } from '../theme.svelte';
import './admin.css';
import App from './App.svelte';

applyTheme();
mount(App, { target: document.getElementById('app')! });
