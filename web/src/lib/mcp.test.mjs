import test from 'node:test';
import assert from 'node:assert/strict';
import { mcpConfigSnippet, mcpEndpointURL } from './mcp.mjs';

test('mcpEndpointURL strips trailing slashes from the origin', () => {
  assert.equal(mcpEndpointURL('https://onshelf.example.com'), 'https://onshelf.example.com/api/v1/mcp');
  assert.equal(mcpEndpointURL('https://onshelf.example.com/'), 'https://onshelf.example.com/api/v1/mcp');
  assert.equal(mcpEndpointURL('http://10.0.0.5:8085//'), 'http://10.0.0.5:8085/api/v1/mcp');
});

test('mcpEndpointURL falls back to the same-origin path when origin is empty', () => {
  assert.equal(mcpEndpointURL(''), '/api/v1/mcp');
  assert.equal(mcpEndpointURL(undefined), '/api/v1/mcp');
});

test('mcpConfigSnippet uses the placeholder token when none is given', () => {
  const expected = JSON.stringify(
    {
      mcpServers: {
        onshelf: {
          type: 'http',
          url: 'https://onshelf.example.com/api/v1/mcp',
          headers: { Authorization: 'Bearer onshelf_your_key_here' }
        }
      }
    },
    null,
    2
  );
  assert.equal(mcpConfigSnippet('https://onshelf.example.com/', undefined), expected);
  assert.equal(mcpConfigSnippet('https://onshelf.example.com', '   '), expected);
});

test('mcpConfigSnippet substitutes an explicit token and emits 2-space JSON', () => {
  const snippet = mcpConfigSnippet('https://onshelf.example.com', 'onshelf_abc123');
  assert.match(snippet, /^\{\n  "mcpServers": \{/);
  assert.equal(JSON.parse(snippet).mcpServers.onshelf.headers.Authorization, 'Bearer onshelf_abc123');
  assert.equal(JSON.parse(snippet).mcpServers.onshelf.url, 'https://onshelf.example.com/api/v1/mcp');
  assert.equal(JSON.parse(snippet).mcpServers.onshelf.type, 'http');
});

test('mcpConfigSnippet uses the fallback path when origin is empty', () => {
  assert.equal(JSON.parse(mcpConfigSnippet('', 'onshelf_k')).mcpServers.onshelf.url, '/api/v1/mcp');
});
