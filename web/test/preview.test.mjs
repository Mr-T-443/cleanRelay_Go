import { test } from 'node:test';
import assert from 'node:assert/strict';
import Hjson from 'hjson/bundle/hjson.js';
import { previewRequest } from '../src/lib/preview.ts';

test('renders real multiline arguments and leaves shell escapes intact', () => {
  const cmd = ['echo "phase" && \\', 'for i in 1 2; do', '  printf "%s\\n" "$i"', 'done'].join('\n');
  const payload = {cmd, target:'miboxarm'};
  const view = previewRequest(JSON.stringify(payload));
  assert.equal(view.command, cmd);
  assert.equal(view.format, 'Hjson');
  assert.match(view.text, /'''/);
  assert.deepEqual(Hjson.parse(view.text), payload);
});

test('keeps clipped and unsafe payloads verbatim', () => {
  for (const raw of ['{"cmd":"a', '{"id":9007199254740993}', 'x'.repeat(512001)]) {
    assert.equal(previewRequest(raw).text, raw);
  }
});
