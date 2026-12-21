import test from 'node:test';
import assert from 'node:assert/strict';
import { createShelfActions } from './shelfActions.mjs';

function setup() {
  let open = false, focused = '', dispatched = [];
  const trigger = { focus: () => { focused = 'trigger'; } };
  const items = ['add', 'buyback'].map(name => ({ focus: () => { focused = name; } }));
  const controller = createShelfActions({ setOpen: value => { open = value; }, trigger: () => trigger,
    items: () => items, contains: target => target === trigger || items.includes(target),
    dispatch: action => { assert.equal(open, false); assert.equal(focused, 'trigger'); dispatched.push(action); } });
  const key = (key, target = trigger) => { let prevented = false; const result = controller.keydown({ key, target, preventDefault() { prevented = true; } }); return { result, prevented }; };
  return { controller, key, trigger, items, state: () => ({ open, focused, dispatched }) };
}

test('opens, navigates, dismisses and dispatches actions', async () => {
  const x = setup();
  assert.equal(x.controller.toggle(), 0);
  x.items[0].focus();
  assert.equal(x.key('ArrowDown', x.items[0]).prevented, true);
  assert.equal(x.state().focused, 'buyback');
  x.key('Home', x.items[1]);
  assert.equal(x.state().focused, 'add');
  x.controller.activate('buyback', false);
  assert.equal(x.state().open, true);
  x.controller.activate('add');
  assert.deepEqual(x.state().dispatched, ['add']);
  assert.equal(x.key('ArrowUp').result, -1);
  x.controller.activate('buyback');
  assert.deepEqual(x.state().dispatched, ['add', 'buyback']);
  x.controller.toggle();
  x.key('Escape', x.items[0]);
  assert.equal(x.state().focused, 'trigger');
  assert.equal(x.state().open, false);
  x.controller.toggle();
  x.controller.outside({ target: x.items[0] });
  assert.equal(x.state().open, true);
  x.controller.outside({ target: {} });
  assert.equal(x.state().open, false);
  x.controller.toggle();
  assert.equal(x.key('Tab', x.items[0]).prevented, false);
  await new Promise(resolve => setTimeout(resolve, 1));
  assert.equal(x.state().open, false);
});
