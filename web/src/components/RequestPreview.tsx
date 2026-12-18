import * as Hjson from 'hjson/bundle/hjson.js';
import hljs from 'highlight.js/lib/core';
import bash from 'highlight.js/lib/languages/bash';
import 'highlight.js/styles/github-dark.css';

hljs.registerLanguage('bash', bash);

export function previewRequest(raw: string) {
  const fallback = { text: raw, command: '', format: 'JSON' };
  if (!raw || raw.length > 512_000) return fallback;
  try {
    const args = JSON.parse(raw, (_, value) => {
      if (Number.isInteger(value) && !Number.isSafeInteger(value)) throw Error('Unsafe integer');
      return value;
    });
    const command = typeof args?.cmd === 'string' ? args.cmd : '';
    const text = Hjson.stringify(args, { space: 2, bracesSameLine: true });
    if (JSON.stringify(Hjson.parse(text)) !== JSON.stringify(args)) return { ...fallback, command };
    return { text, command, format: 'Hjson' };
  } catch {
    return fallback;
  }
}

export function CommandPreview({command, wrap}: {command: string; wrap: boolean}) {
  const style = 'hljs max-h-[32rem] overflow-auto rounded-lg p-3 font-mono-code text-xs ' +
    (wrap ? 'whitespace-pre-wrap break-all' : 'whitespace-pre');
  if (command.length > 64000) return <pre className={style}>{command}</pre>;
  const html = hljs.highlight(command, {language: 'bash'}).value;
  return <pre className={style}><code dangerouslySetInnerHTML={{__html: html}} /></pre>;
}
