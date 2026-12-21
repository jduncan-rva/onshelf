// Shared interaction logic for the Shelf action menu. Elements are supplied lazily
// because the menu only exists while open.
export function createShelfActions({ setOpen, trigger, items, contains, dispatch }) {
  let open = false;
  function close(restore = false) {
    if (!open) return;
    open = false;
    setOpen(false);
    if (restore) trigger()?.focus();
  }
  function show(index = 0) {
    open = true;
    setOpen(true);
    return index;
  }
  function toggle() {
    if (open) close();
    else return show();
  }
  function keydown(event) {
    if (event.key === 'Escape') {
      if (open) { event.preventDefault(); close(true); }
    } else if (event.key === 'Tab') {
      setTimeout(() => close(), 0);
    } else if (['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(event.key)) {
      event.preventDefault();
      if (!open) return show(event.key === 'ArrowUp' || event.key === 'End' ? -1 : 0);
      const entries = items();
      const current = entries.indexOf(event.target);
      const index = event.key === 'Home' ? 0 : event.key === 'End' ? entries.length - 1 :
        (current + (event.key === 'ArrowDown' ? 1 : -1) + entries.length) % entries.length;
      entries[index]?.focus();
    }
  }
  function outside(event) { if (open && !contains(event.target)) close(); }
  function activate(action, available = true) {
    if (!available) return;
    close(true);
    dispatch(action);
  }
  return { toggle, keydown, outside, activate };
}
