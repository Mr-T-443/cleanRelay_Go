import Hjson from 'hjson/bundle/hjson.js';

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
