import { createServer } from 'vite';
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';

test('activity and guidance render a busy relay safely', async () => {
  const vite = await createServer({ server: { middlewareMode: true, hmr: false }, optimizeDeps: { noDiscovery: true } });
  try {
    const { ActivityView } = await vite.ssrLoadModule('/src/views/ActivityView.tsx');
    const { GuidanceView } = await vite.ssrLoadModule('/src/views/GuidanceView.tsx');
    const state = {
      settings: {}, stats: { avg_latency_ms: 5 }, tools: [], tool_metrics: [],
      clients: ['one', 'two'].map(id => ({ id, service: 'Codex', last_seen: new Date().toISOString() })),
      audit: Array.from({length: 57}, (_, i) => ({
        id: String(i), from: 'Codex', tool: 'exec', status: i === 2 ? 'error' : 'allowed',
        args: JSON.stringify({ cmd: 'echo <script>alert(1)</script>' }), ms: i, error: i === 2 ? 'SSH disconnected' : '',
      })),
    };
    const activity = renderToStaticMarkup(createElement(ActivityView, { state }));
    assert.match(activity, /Show more · 7 remaining/);
    assert.match(activity, /SSH disconnected/);
    assert.doesNotMatch(activity, /<script>/);
    const guidance = renderToStaticMarkup(createElement(GuidanceView, { state }));
    assert.match(guidance, /2 connections/);
    assert.equal(guidance.split('value="service:Codex"').length, 2);
  } finally { await vite.close(); }
});
