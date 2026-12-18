declare module 'hjson/bundle/hjson.js' {
  export function stringify(value: unknown, options: {space: number; bracesSameLine: boolean}): string;
  export function parse(text: string): unknown;
}
