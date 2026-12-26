<script lang="ts">
  import { onDestroy, onMount } from 'svelte';
  import { QrCode } from 'lucide-svelte';
  import {
    deleteHomeKitCamera, getHomeKitSettings, getHomeKitSetup, getHomeKitSnapshot,
    resetHomeKitPairing, saveHomeKitCamera, setHomeKitEnabled,
    type HomeKitAccessory, type HomeKitCamera, type HomeKitSettings,
  } from '$lib/api/homekit';
  import { listStreams, type StreamInfo } from '$lib/api/streams';
  import { t } from '$lib/i18n';
  import ConfirmDialog from './ConfirmDialog.svelte';

  const controller = new AbortController();
  const encoder = new TextEncoder();
  let settings = $state<HomeKitSettings>();
  let streams = $state<StreamInfo[]>([]);
  let draft = $state<HomeKitAccessory>();
  let advanced = $state(false);
  let busy = $state(false);
  let error = $state('');
  let confirm = $state<'reset' | HomeKitAccessory>();
  let setup = $state<{ qr: string; pin: string }>();
  let setupRequest: AbortController | undefined;
  let visible = $state(!document.hidden);
  let pollFailed = $state(false);
  let preview = $state<
    | { state: 'loading' | 'failed' }
    | { state: 'ready'; url: string }
  >();
  let previewRequest: AbortController | undefined;

  const bridge = $derived(settings?.bridge);
  const enabled = $derived(settings?.supported && bridge?.enabled);
  const shared = $derived(settings?.accessories.filter(c => c.enabled).length ?? 0);
  const tooLong = $derived(draft && encoder.encode(draft.name.trim()).length > 48);

  function streamKey(s: { app_name?: string; stream_id: string }) {
    return (s.app_name || 'live') + '/' + s.stream_id;
  }

  function defaultCamera(s: StreamInfo): HomeKitCamera {
    const label = (s.name?.trim() || s.camera_name?.trim() || s.stream_id).replace(/\p{Cc}/gu, ' ');
    const { read } = encoder.encodeInto(label, new Uint8Array(48));
    return {
      app_name: s.app_name || 'live', stream_id: s.stream_id, name: label.slice(0, read).trim(),
      enabled: false, audio: false,
    };
  }

  const rows = $derived.by(() => {
    const catalog = new Map(streams.map(s => [streamKey(s), s]));
    const saved = new Map(settings?.accessories.map(c => [streamKey(c), c]));
    // Keep saved cameras available for removal even if their stream disappears.
    return [...new Set([...catalog.keys(), ...saved.keys()])].map(key => {
      const stream = catalog.get(key);
      const accessory = saved.get(key);
      const camera = accessory ?? defaultCamera(stream!);
      const unavailable = !stream ? 'homekit.missing' :
        stream.video_codec && !/^(h\.?264|avc|avc1|unknown|-)$/i.test(stream.video_codec) ? 'homekit.codec' : '';
      const audioAvailable = !stream?.audio_codec || /^(opus|unknown|-)$/i.test(stream.audio_codec);
      return { key, camera, accessory, unavailable, audioAvailable };
    });
  });

  function hideSetup() {
    setupRequest?.abort();
    setupRequest = undefined;
    setup = undefined;
  }

  function closePreview() {
    previewRequest?.abort();
    previewRequest = undefined;
    if (preview?.state === 'ready') URL.revokeObjectURL(preview.url);
    preview = undefined;
  }

  function closeDetails() {
    hideSetup();
    closePreview();
  }

  function edit(camera?: HomeKitAccessory) {
    closeDetails();
    draft = camera && { ...camera };
  }

  async function testSnapshot(id: string) {
    closeDetails();
    const request = new AbortController();
    previewRequest = request;
    preview = { state: 'loading' };
    try {
      const image = await getHomeKitSnapshot(id, request.signal);
      if (request.signal.aborted) return;
      if (image.type !== 'image/jpeg' || !image.size) throw new Error();
      preview = { state: 'ready', url: URL.createObjectURL(image) };
    } catch {
      if (!request.signal.aborted) preview = { state: 'failed' };
    }
  }

  function setVisible(value: boolean) {
    visible = value;
    if (!value) closeDetails();
  }

  async function run(action: () => Promise<void>) {
    if (busy) return;
    closeDetails();
    busy = true;
    error = '';
    try {
      await action();
    } catch (e) {
      if (!controller.signal.aborted) error = e instanceof Error ? e.message : t('homekit.failed');
    } finally {
      busy = false;
    }
  }

  function update(action: () => Promise<HomeKitSettings>, reloadStreams = false) {
    return run(async () => {
      settings = await action();
      draft = undefined;
      pollFailed = false;
      if (!settings.supported || !settings.bridge.enabled) {
        streams = [];
        advanced = false;
        return;
      }
      if (!reloadStreams) return;
      const all: StreamInfo[] = [];
      while (true) {
        const page = await listStreams({ limit: 100, offset: all.length }, controller.signal);
        all.push(...page.streams);
        if (!page.streams.length || all.length >= page.total) break;
      }
      streams = all;
    });
  }

  function refresh() {
    return update(() => getHomeKitSettings(controller.signal), true);
  }

  function save(camera: HomeKitCamera) {
    return update(() => saveHomeKitCamera({ ...camera, name: camera.name.trim() }, controller.signal));
  }

  function applyConfirmation() {
    const action = confirm;
    confirm = undefined;
    if (action === 'reset') return update(() => resetHomeKitPairing(controller.signal));
    if (action) return update(() => deleteHomeKitCamera(action.id, controller.signal));
  }

  function showSetup() {
    return run(async () => {
      const request = new AbortController();
      setupRequest = request;
      try {
        const code = await getHomeKitSetup(request.signal);
        if (!request.signal.aborted) setup = code;
      } catch (e) {
        if (!request.signal.aborted) throw e;
      }
    });
  }

  $effect(() => {
    if (!setup) return;
    const timeout = setTimeout(hideSetup, 120000);
    return () => clearTimeout(timeout);
  });

  $effect(() => {
    if (!visible || !enabled || busy || draft || confirm) return;
    const poll = new AbortController();
    let checking = false;
    const interval = setInterval(async () => {
      if (checking) return;
      checking = true;
      try {
        const status = await getHomeKitSettings(poll.signal);
        if (poll.signal.aborted) return;
        settings = status;
        pollFailed = false;
        if (!status.supported || !status.bridge.enabled || !status.bridge.running || status.bridge.paired) hideSetup();
      } catch {
        if (!poll.signal.aborted) {
          closeDetails();
          pollFailed = true;
        }
      } finally {
        checking = false;
      }
    }, 4000);
    return () => {
      poll.abort();
      clearInterval(interval);
    };
  });

  onMount(() => { void refresh(); });
  onDestroy(() => { controller.abort(); closeDetails(); });
</script>

<svelte:document onvisibilitychange={() => setVisible(!document.hidden)} />
<svelte:window onpagehide={() => setVisible(false)} onpageshow={() => setVisible(!document.hidden)} />

{#snippet toggle(label: string, checked: boolean, action: () => void, unavailable = false)}
  <button type="button" role="switch" aria-label={label} aria-checked={checked} onclick={action}
    disabled={busy || !!draft || unavailable}
    class="inline-flex items-center h-10 shrink-0 disabled:opacity-50 enabled:cursor-pointer">
    <span class="inline-flex h-6 w-11 items-center rounded-full transition-colors {checked ? 'bg-blue-600' : 'bg-gray-500'}">
      <span class="h-4 w-4 rounded-full bg-white shadow-sm transition-transform {checked ? 'translate-x-6' : 'translate-x-1'}"></span>
    </span>
  </button>
{/snippet}

<section class="card p-4 sm:p-6 space-y-4" aria-label="HomeKit">
  <div class="flex items-start justify-between gap-4">
    <div class="space-y-1">
      <div class="flex flex-wrap gap-2 items-center">
        <h3 class="text-lg font-semibold th-text-primary">HomeKit</h3>
        {#if enabled && bridge}
          <span class="badge {bridge.paired ? 'badge-success' : 'badge-neutral'}">
            {t(bridge.paired ? 'homekit.paired' : 'homekit.unpaired')}
          </span>
        {/if}
      </div>
      <p class="text-sm th-text-secondary">{t('homekit.description')}</p>
    </div>
    {#if settings?.supported}
      {@render toggle('HomeKit', settings.bridge.enabled, () => update(() => setHomeKitEnabled(!enabled, controller.signal), true))}
    {:else if error}
      <button type="button" class="btn btn-secondary btn-sm" disabled={busy} onclick={refresh}>{t('common.refresh')}</button>
    {/if}
  </div>

  {#if error || pollFailed}<p class="text-sm th-color-danger" role="alert">{error || t('homekit.failed')}</p>{/if}
  {#if !settings && busy}
    <p class="text-sm th-text-secondary">{t('common.loading')}</p>
  {:else if settings && !settings.supported}
    <p class="text-sm th-text-secondary">{t('homekit.unsupported')}</p>
  {:else if enabled && bridge}
    {#if !bridge.running}
      <p class="text-sm th-color-danger" role="alert">{bridge.error || t('homekit.stopped')}</p>
    {:else if !bridge.paired}
      <button type="button" class="btn gap-2 {setup ? 'btn-secondary' : 'btn-primary'}" disabled={busy || !!draft}
        aria-expanded={!!setup} onclick={setup ? hideSetup : showSetup}>
        <QrCode size={17} aria-hidden="true" />
        {t(setup ? 'homekit.hide' : 'homekit.show')}
      </button>
      {#if setup}
        <div class="flex flex-col sm:flex-row items-center gap-4 rounded-xl th-bg-secondary p-4">
          <img class="bg-white rounded-lg p-2 shrink-0" width="192" height="192" src={setup.qr} alt={t('homekit.qr')} />
          <div class="space-y-2">
            <p class="font-mono text-2xl th-text-primary tracking-wider">{setup.pin}</p>
            <p class="text-sm th-text-secondary">{t('homekit.pairing')}</p>
          </div>
        </div>
      {/if}
    {/if}

    <div class="border-t th-border pt-4">
      <div class="flex justify-between items-center gap-2">
        <h4 class="text-base font-medium th-text-primary">{t('homekit.cameras')} · {shared}/{rows.length}</h4>
        <button type="button" class="btn btn-sm btn-ghost shrink-0" disabled={busy || !!draft} onclick={refresh}>{t('common.refresh')}</button>
      </div>
      <p class="text-xs th-text-secondary mb-2">{t('homekit.interruption')}</p>
      {#each rows as { key, camera, accessory, unavailable, audioAvailable } (key)}
        <article class="py-3 border-b last:border-0 th-border" aria-label={camera.name}>
          <div class="flex items-center gap-2 sm:gap-4">
            <div class="min-w-0 flex-1">
              <h5 class="font-medium th-text-primary break-all">{camera.name}</h5>
              <p class="text-xs th-text-secondary break-all">
                {key}
                {#if accessory?.sessions} · {t('homekit.sessions', { count: accessory.sessions })}{/if}
              </p>
              {#if unavailable}<p class="text-xs th-text-secondary mt-1">{t(unavailable)}</p>{/if}
            </div>
            {#if accessory}
              <button type="button" class="btn btn-sm btn-ghost" disabled={busy || (!!draft && draft.id !== accessory.id)}
                aria-expanded={draft?.id === accessory.id} onclick={() => edit(draft ? undefined : accessory)}>
                {t('homekit.more')}
              </button>
            {/if}
            {@render toggle(camera.name, camera.enabled, () => save({ ...camera, enabled: !camera.enabled }), !camera.enabled && !!unavailable)}
          </div>
          {#if accessory && draft && draft.id === accessory.id}
            <fieldset class="mt-3 rounded-xl th-bg-secondary p-3 sm:p-4 space-y-3 min-w-0" disabled={busy}>
              <div class="flex flex-col sm:flex-row gap-3 sm:items-end">
                <div class="flex-1 min-w-0">
                  <label class="input-label" for="hk-name">{t('homekit.name')}</label>
                  <input id="hk-name" class="input min-h-10 w-full" bind:value={draft.name} aria-invalid={tooLong} />
                  {#if tooLong}<p class="mt-1 text-xs th-color-danger" role="alert">{t('homekit.nameLimit')}</p>{/if}
                </div>
                <label class="flex min-h-10 gap-2 items-center text-sm th-text-primary">
                  <input type="checkbox" bind:checked={draft.audio} disabled={!audioAvailable && !draft.audio} />
                  {t('homekit.audio')}
                </label>
              </div>
              <div class="flex flex-wrap gap-2 items-center">
                {#if camera.enabled && bridge.running}
                  {#if preview && preview.state !== 'failed'}
                    <button type="button" class="btn btn-sm btn-secondary" onclick={closePreview}>{t('homekit.closeSnapshot')}</button>
                  {:else}
                    <button type="button" class="btn btn-sm btn-secondary" onclick={() => testSnapshot(accessory.id)}>{t('homekit.snapshot')}</button>
                  {/if}
                {/if}
                <button type="button" class="btn btn-sm btn-ghost th-color-danger mr-auto"
                  onclick={() => { closeDetails(); confirm = accessory; }}>{t('common.delete')}</button>
                <button type="button" class="btn btn-sm btn-secondary" onclick={() => edit()}>{t('common.cancel')}</button>
                <button type="button" class="btn btn-sm btn-primary" disabled={!draft.name.trim() || tooLong}
                  onclick={() => draft && save(draft)}>{t('common.save')}</button>
              </div>
              {#if preview?.state === 'loading'}
                <p class="text-sm th-text-secondary" role="status">{t('common.loading')}</p>
              {:else if preview?.state === 'failed'}
                <p class="text-sm th-color-danger" role="alert">{t('homekit.snapshotFailed')}</p>
              {:else if preview?.state === 'ready'}
                <img class="block w-full max-w-lg h-auto rounded-lg" src={preview.url} alt={t('homekit.snapshotAlt', { name: camera.name })} />
              {/if}
            </fieldset>
          {/if}
        </article>
      {:else}
        <p class="text-sm th-text-secondary py-3">{t(busy ? 'common.loading' : 'homekit.noStreams')}</p>
      {/each}
    </div>

    <div class="border-t th-border pt-3 space-y-3">
      <button type="button" class="flex items-center gap-2 cursor-pointer text-sm th-text-secondary" aria-expanded={advanced}
        onclick={() => advanced = !advanced}>
        <span class="border-r border-b w-2 h-2 {advanced ? 'rotate-45' : '-rotate-45'}"></span>
        {t('homekit.advanced')}
      </button>
      {#if advanced}
        <p class="text-sm th-text-secondary">{t('homekit.port')} {bridge.port} · {t('homekit.network')}</p>
        <button type="button" class="btn btn-sm btn-secondary th-color-danger" disabled={busy || !!draft}
          onclick={() => { closeDetails(); confirm = 'reset'; }}>{t('homekit.reset')}</button>
      {/if}
    </div>
  {/if}
</section>

{#if confirm}
  <ConfirmDialog
    title={t(confirm === 'reset' ? 'homekit.reset' : 'common.delete')}
    message={confirm === 'reset' ? t('homekit.resetConfirm') : t('homekit.deleteConfirm', { name: confirm.name })}
    onconfirm={applyConfirmation}
    oncancel={() => confirm = undefined}
  />
{/if}
