declare module 'hjson/bundle/hjson.js' {
  function stringify(value: unknown, options: {space: number; bracesSameLine: boolean}): string;
  function parse(text: string): unknown;
  const Hjson: { stringify: typeof stringify; parse: typeof parse };
  export default Hjson;
}
