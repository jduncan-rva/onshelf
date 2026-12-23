<script lang="ts">
  interface Props {
    value?: string;
    placeholder: string;
    oninput?: (e: Event & { currentTarget: HTMLInputElement }) => void;
    onclear?: () => void;
    onsubmit?: (e: SubmitEvent) => void;
  }
  let {
    value = $bindable(''),
    placeholder,
    oninput,
    onclear,
    onsubmit
  }: Props = $props();

  function handleSubmit(e: SubmitEvent) {
    e.preventDefault();
    onsubmit?.(e);
  }

  function handleClear() {
    value = '';
    onclear?.();
  }
</script>

<form onsubmit={handleSubmit} class="flex min-w-0 flex-1 items-center gap-1.5 sm:gap-2">
  <label for="catalog-search" class="field-label sr-only shrink-0 sm:not-sr-only">
    Search
  </label>
  <div class="relative flex min-w-0 flex-1 items-center">
    <svg class="pointer-events-none absolute left-3 h-4 w-4" style="color: var(--ink-faint);" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" aria-hidden="true">
      <path stroke-linecap="round" stroke-linejoin="round" d="m21 21-4.35-4.35m0 0A7.5 7.5 0 1 0 6.05 6.05a7.5 7.5 0 0 0 10.6 10.6Z" />
    </svg>
    <input
      id="catalog-search"
      name="q"
      type="search"
      bind:value
      {oninput}
      {placeholder}
      class="input-field search-input w-full pl-9 {value ? 'pr-11' : 'pr-3 sm:pr-9'}"
    />
    {#if value}
      <button
        type="button"
        onclick={handleClear}
        aria-label="Clear search"
        class="absolute right-0 flex h-full min-w-11 items-center justify-center rounded-r-[10px]"
        style="color: var(--ink-muted);"
      >
        <svg class="h-4 w-4" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
          <path d="M6 18 18 6M6 6l12 12" />
        </svg>
      </button>
    {:else}
      <kbd
        aria-hidden="true"
        class="font-mono-meta pointer-events-none absolute right-2.5 hidden rounded border px-1.5 py-0.5 text-xs leading-none sm:inline-flex"
        style="border-color: var(--border); background-color: var(--bg); color: var(--ink-faint);"
      >/</kbd>
    {/if}
  </div>
</form>
