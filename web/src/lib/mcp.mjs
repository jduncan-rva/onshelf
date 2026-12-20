/**
 * MCP connection helpers for the Settings view. Pure functions so node unit tests can cover them.
 */

const PLACEHOLDER_TOKEN = 'onshelf_your_key_here';

/** Streamable HTTP MCP endpoint for an origin, or the same-origin path when no origin is known. */
export function mcpEndpointURL(origin) {
  const base = String(origin ?? '').replace(/\/+$/, '');
  return `${base}/api/v1/mcp`;
}

/** Pretty-printed client config matching the README snippet. Blank tokens fall back to a placeholder. */
export function mcpConfigSnippet(origin, token) {
  const key = String(token ?? '').trim() || PLACEHOLDER_TOKEN;
  const config = {
    mcpServers: {
      onshelf: {
        type: 'http',
        url: mcpEndpointURL(origin),
        headers: { Authorization: `Bearer ${key}` }
      }
    }
  };
  return JSON.stringify(config, null, 2);
}
