<script>
  let { text, end = '' } = $props();
</script>

<footer class="num"><span>{text}</span>{#if end}<span>{end}</span>{/if}</footer>

<style>
  footer { display: flex; justify-content: space-between; gap: var(--s3); margin-top: auto; padding-top: var(--s2); border-top: 1px solid var(--line); font-size: var(--t-micro); color: var(--dim); }
</style>
