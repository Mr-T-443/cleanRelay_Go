import { useMemo } from 'react';
import { DiffViewer } from './DiffViewer';

interface SyntaxCodeProps {
  text: string;
  mode?: 'auto' | 'json' | 'raw';
  wrap?: boolean;
  maxHeightClass?: string;
}

interface JsonToken {
  kind: 'key' | 'string' | 'number' | 'bool' | 'punct';
  val: string;
}

const JSON_TOKEN_RE = /("(?:\\u[a-fA-F0-9]{4}|\\[^u]|[^\\"])*"(?:\s*:)?|\b(?:true|false|null)\b|-?\d+(?:\.\d*)?(?:[eE][+-]?\d+)?)/g;

function tokenizeJSON(src: string): JsonToken[] {
  const out: JsonToken[] = [];
  let last = 0;
  let m: RegExpExecArray | null;
  JSON_TOKEN_RE.lastIndex = 0;
  while ((m = JSON_TOKEN_RE.exec(src)) !== null) {
    if (m.index > last) {
      out.push({ kind: 'punct', val: src.slice(last, m.index) });
    }
    const tok = m[0];
    if (tok.startsWith('"')) {
      if (tok.endsWith(':')) {
        out.push({ kind: 'key', val: tok.slice(0, -1) });
        out.push({ kind: 'punct', val: ':' });
      } else {
        out.push({ kind: 'string', val: tok });
      }
    } else if (tok === 'true' || tok === 'false' || tok === 'null') {
      out.push({ kind: 'bool', val: tok });
    } else {
      out.push({ kind: 'number', val: tok });
    }
    last = m.index + tok.length;
  }
  if (last < src.length) {
    out.push({ kind: 'punct', val: src.slice(last) });
  }
  return out;
}

function isUnifiedDiff(text: string): boolean {
  return (text.includes('\n--- ') && text.includes('\n+++ ') && text.includes('\n@@ ')) ||
    (text.startsWith('--- ') && text.includes('\n+++ ') && text.includes('\n@@ '));
}

function tryPrettyJSON(text: string): string | null {
  const trimmed = text.trim();
  if (!trimmed.startsWith('{') && !trimmed.startsWith('[')) return null;
  if (trimmed.length > 120_000) return null;
  try {
    return JSON.stringify(JSON.parse(trimmed), null, 2);
  } catch {
    return null;
  }
}

function extractLeadingJSONHeader(text: string): { header: Record<string, unknown>; rest: string } | null {
  const nl = text.indexOf('\n');
  if (nl <= 0 || nl > 1000) return null;
  const first = text.slice(0, nl).trim();
  if (!first.startsWith('{') || !first.endsWith('}')) return null;
  try {
    const obj = JSON.parse(first) as Record<string, unknown>;
    if (obj && typeof obj === 'object' && !Array.isArray(obj)) {
      return { header: obj, rest: text.slice(nl + 1) };
    }
  } catch {
    return null;
  }
  return null;
}

const TOKEN_COLORS: Record<JsonToken['kind'], string> = {
  key: '#38bdf8',
  string: '#34d399',
  number: '#fbbf24',
  bool: '#c084fc',
  punct: 'var(--text-secondary)',
};

function renderShellLine(line: string, i: number) {
  let color = 'var(--text-primary)';
  let bg = 'transparent';
  if (line.startsWith('=== [OK]')) {
    color = '#34d399';
    bg = 'rgba(16,185,129,0.08)';
  } else if (line.startsWith('=== [ERR]') || line.startsWith('=== [FAIL]')) {
    color = '#f87171';
    bg = 'rgba(239,68,68,0.08)';
  } else if (line.startsWith('Exit code: 0')) {
    color = '#34d399';
  } else if (line.startsWith('Exit code:')) {
    color = '#f87171';
  } else if (line.startsWith('[HostTime:') || line.startsWith('[Terminal:') || line.startsWith('[Mode:')) {
    color = '#94a3b8';
  }
  return (
    <div key={i} style={{ color, backgroundColor: bg }}>
      {line || ' '}
    </div>
  );
}

export function SyntaxCode({ text, mode = 'auto', wrap = true, maxHeightClass = 'max-h-[28rem]' }: SyntaxCodeProps) {
  const wrapClass = wrap ? 'whitespace-pre-wrap break-words' : 'whitespace-pre';

  const parsed = useMemo(() => {
    if (mode === 'raw' || text.length > 160_000) {
      return { kind: 'raw' as const, body: text };
    }
    const jsonText = tryPrettyJSON(text);
    if (mode === 'json' || jsonText !== null) {
      return { kind: 'json' as const, tokens: tokenizeJSON(jsonText ?? text) };
    }
    const split = extractLeadingJSONHeader(text);
    const body = split ? split.rest : text;
    if (isUnifiedDiff(body)) {
      return { kind: 'diff' as const, header: split?.header, body };
    }
    return { kind: 'shell' as const, header: split?.header, lines: body.split('\n') };
  }, [mode, text]);

  const headerBar =
    'header' in parsed && parsed.header ? (
      <div
        className="mb-1.5 flex flex-wrap items-center gap-1.5 rounded border px-2 py-1 font-mono-code text-[11px]"
        style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
      >
        {Object.entries(parsed.header).map(([k, v]) => (
          <span key={k} className="rounded bg-sky-500/10 px-1.5 py-0.5">
            <span style={{ color: '#38bdf8' }}>{k}</span>
            <span style={{ color: 'var(--text-muted)' }}>=</span>
            <span style={{ color: v === false ? '#f87171' : '#34d399' }}>{String(v)}</span>
          </span>
        ))}
      </div>
    ) : null;

  if (parsed.kind === 'raw') {
    return (
      <pre
        className={`font-mono-code ${maxHeightClass} overflow-auto rounded border p-2.5 text-xs ${wrapClass}`}
        style={{ borderColor: 'var(--border-subtle)', backgroundColor: 'var(--bg-card)' }}
      >
        {parsed.body}
      </pre>
    );
  }

  if (parsed.kind === 'json') {
    return (
      <pre
        className={`font-mono-code ${maxHeightClass} overflow-auto rounded border p-2.5 text-xs leading-relaxed ${wrapClass}`}
        style={{ borderColor: 'var(--border-subtle)', backgroundColor: 'var(--bg-card)' }}
      >
        {parsed.tokens.map((t, i) => (
          <span key={i} style={{ color: TOKEN_COLORS[t.kind] }}>
            {t.val}
          </span>
        ))}
      </pre>
    );
  }

  if (parsed.kind === 'diff') {
    return (
      <div>
        {headerBar}
        <DiffViewer content={parsed.body} />
      </div>
    );
  }

  return (
    <div>
      {headerBar}
      <pre
        className={`font-mono-code ${maxHeightClass} overflow-auto rounded border p-2.5 text-xs leading-relaxed ${wrapClass}`}
        style={{ borderColor: 'var(--border-subtle)', backgroundColor: 'var(--bg-card)' }}
      >
        {parsed.lines.map(renderShellLine)}
      </pre>
    </div>
  );
}
