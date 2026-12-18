import hljs from 'highlight.js/lib/core';
import bash from 'highlight.js/lib/languages/bash';
import 'highlight.js/styles/github-dark.css';

hljs.registerLanguage('bash', bash);

export function CommandPreview({command, wrap}: {command: string; wrap: boolean}) {
  const style = 'hljs max-h-[32rem] overflow-auto rounded-lg p-3 font-mono-code text-xs ' +
    (wrap ? 'whitespace-pre-wrap break-all' : 'whitespace-pre');
  if (command.length > 64000) return <pre className={style}>{command}</pre>;
  const html = hljs.highlight(command, {language: 'bash'}).value;
  return <pre className={style}><code dangerouslySetInnerHTML={{__html: html}} /></pre>;
}
