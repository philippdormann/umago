<script lang="ts">
  // Ported from mapcn-svelte (MIT) with SvelteKit and Tailwind removed. A
  // tile-less MapLibre canvas; children add layers via the "map" context.
  import { onMount, setContext } from 'svelte'
  import * as MapLibreGL from 'maplibre-gl'
  import 'maplibre-gl/dist/maplibre-gl.css'
  import workerUrl from 'maplibre-gl/dist/maplibre-gl-worker.mjs?url'

  // MapLibre's default worker URL assumes the unbundled layout (the worker
  // sitting next to the main chunk); Vite only emits the worker file when it
  // is imported, so point MapLibre at the emitted asset explicitly.
  MapLibreGL.setWorkerUrl(workerUrl)

  const blankStyle: MapLibreGL.StyleSpecification = {
    version: 8,
    sources: {},
    layers: [{ id: 'background', type: 'background', paint: { 'background-color': 'rgba(0,0,0,0)' } }],
  }

  interface Props {
    children?: import('svelte').Snippet
    center?: [number, number]
    zoom?: number
    options?: Omit<MapLibreGL.MapOptions, 'container' | 'style'>
    map?: MapLibreGL.Map | null
    /** 'globe' renders a 3D globe (no tiles needed). */
    projection?: 'mercator' | 'globe'
  }
  let { children, center = [10, 20], zoom = 1, options = {}, map = $bindable(null), projection = 'mercator' }: Props = $props()

  let container: HTMLDivElement
  let isLoaded = $state(false)
  let theme = $state<'light' | 'dark'>('light')

  function readTheme(): 'light' | 'dark' {
    return document.documentElement.classList.contains('dark') ? 'dark' : 'light'
  }

  setContext('map', {
    getMap: () => map,
    isLoaded: () => isLoaded,
    theme: () => theme,
  })

  onMount(() => {
    theme = readTheme()
    // The class observer is authoritative: it fires after ModeWatcher has
    // actually flipped .dark. A prefers-color-scheme listener would read
    // the stale class first (ModeWatcher applies the flip a frame later).
    const observer = new MutationObserver(() => (theme = readTheme()))
    observer.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] })

    const instance = new MapLibreGL.Map({
      container,
      style: blankStyle,
      center,
      zoom,
      fadeDuration: 0,
      renderWorldCopies: false,
      attributionControl: false,
      ...options,
    })
    instance.on('load', () => {
      instance.resize()
      if (projection === 'globe') instance.setProjection({ type: 'globe' })
      isLoaded = true
    })
    // The container may get its final size after MapLibre measured it.
    const ro = new ResizeObserver(() => instance.resize())
    ro.observe(container)
    map = instance
    return () => {
      ro.disconnect()
      observer.disconnect()
      instance.remove()
      map = null
      isLoaded = false
    }
  })
</script>

<div class="map" bind:this={container}>
  {#if map}
    {@render children?.()}
  {/if}
</div>

<style>
  .map { position: relative; width: 100%; height: 100%; }
  /* MapLibre makes the canvas focusable for keyboard pan/zoom — keep a
     visible focus indicator (WCAG 2.4.7). */
  .map :global(.maplibregl-canvas:focus-visible) { outline: 2px solid var(--up-accent-hover); outline-offset: -2px; }
  .map :global(.maplibregl-ctrl-logo) { display: none; }
</style>
