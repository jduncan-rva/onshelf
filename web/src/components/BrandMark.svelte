<script lang="ts">
  interface Props {
    size?: number;
  }
  let { size = 32 }: Props = $props();
</script>

<svg
  width={size}
  height={size}
  viewBox="0 0 64 64"
  fill="none"
  aria-label="OnShelf"
  class="shrink-0"
>
  <circle cx="32" cy="32" r="24" stroke="var(--pine)" stroke-width="5" />
  <rect x="11" y="40" width="42" height="5" fill="var(--pine)" />
  <rect x="20" y="21" width="6.5" height="19" fill="var(--pine)" />
  <rect x="28" y="21" width="6.5" height="19" fill="var(--pine)" />
  <g transform="translate(36.2 40) rotate(-14)">
    <rect x="0" y="-17.5" width="6.5" height="17.5" fill="var(--pine)" />
  </g>
  <polygon points="36,45 42,45 42,51.5 39,49.2 36,51.5" fill="var(--brass)" />
</svg>
