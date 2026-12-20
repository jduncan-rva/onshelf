<script lang="ts">
  // Quiet shape-matched placeholder. Decorative only: it never holds values.
  interface Props {
    class?: string;
  }
  let { class: className = '' }: Props = $props();
</script>

<span class="skeleton {className}" aria-hidden="true"></span>
