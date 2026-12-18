import { Fragment, memo } from 'react';
import hljs from 'highlight.js/lib/core';
import bash from 'highlight.js/lib/languages/bash';
import json from 'highlight.js/lib/languages/json';
import { previewRequest } from '../lib/preview';

hljs.registerLanguage('bash', bash);
hljs.registerLanguage('json', json);

const MAX_COLORED = 64000;
type Preview = ReturnType<typeof previewRequest>;
type Options = {wrap: boolean; compact?: boolean};

function Highlight({text, language}: {text: string; language: 'bash' | 'json'}) {
  // Only highlight.js emits markup. All other tokens are escaped by React.
  const html = hljs.highlight(text, {language}).value;
  return <span className={'syntax-' + language} dangerouslySetInnerHTML={{__html: html}} />;
}

function scalar(text: string, shell: boolean) {
  if (!text) return null;
  if (/^[{}[\]]+$/.test(text)) return <span className="syntax-brace">{text}</span>;
  if (/^(true|false|null)$/.test(text)) return <span className="syntax-literal">{text}</span>;
  if (/^-?\d+(?:\.\d+)?(?:e[+-]?\d+)?$/i.test(text)) return <span className="syntax-number">{text}</span>;
  if (shell) return <Highlight text={text} language="bash" />;
  return <span className="syntax-string">{text}</span>;
}

// Consume only the canonical lines emitted by Hjson.stringify. Keep indentation,
// quotes and delimiters intact so selecting the code yields the displayed text.
const field = /^(\s*)("(?:\\.|[^"\\])*"|[^\s:"{}[\]]+)(:\s*)(.*)$/;
function lineTokens(line: string) {
  const match = field.exec(line);
  if (!match) return <>{line.slice(0, line.length - line.trimStart().length)}{scalar(line.trimStart(), false)}</>;
  const [,space,key,sep,value] = match;
  return <>{space}<span className="syntax-key">{key}</span>{sep}{scalar(value, key === 'cmd')}</>;
}

function hjsonTokens(text: string) {
  const lines = text.split('\n');
  if (lines.length > 4000) return text;
  let multiline = false;
  let shell = false;
  return lines.map((line, index) => {
    const delimiter = line.trim() === "'''";
    if (delimiter) multiline = !multiline;
    const content = multiline && !delimiter ? scalar(line, shell) : lineTokens(line);
    if (!multiline) shell = line.trim() === 'cmd:';
    return <Fragment key={index}>{index > 0 && '\n'}{content}</Fragment>;
  });
}

function codeStyle({wrap,compact}: Options) {
  return 'payload-code font-mono-code ' + (compact ? 'max-h-72 ' : 'max-h-[32rem] ') +
    (wrap ? 'whitespace-pre-wrap' : 'whitespace-pre');
}

export const RequestPreview = memo(function RequestPreview({preview, ...options}: Options & {preview: Preview}) {
  const {format,text} = preview;
  const tokens = text.length > MAX_COLORED ? text :
    format === 'Hjson' ? hjsonTokens(text) : <Highlight text={text} language="json" />;
  return <pre className={codeStyle(options)} data-format={format}><code>{tokens}</code></pre>;
});

export const HistoryRequest = memo(function HistoryRequest({raw,wrap}: {raw:string;wrap:boolean}) {
  return <RequestPreview preview={previewRequest(raw)} wrap={wrap} compact />;
});

export function CommandPreview({command, wrap}: {command: string; wrap: boolean}) {
  return <pre className={codeStyle({wrap}) + ' hljs'}><code>
    {command.length > MAX_COLORED ? command : <Highlight text={command} language="bash" />}
  </code></pre>;
}
