<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1.0" />

<title>
    {{ filled($title ?? null) ? $title.' - '.config('app.name', 'mycpanel') : config('app.name', 'mycpanel') }}
</title>

<link rel="icon" href="/favicon.ico" sizes="any">
<link rel="icon" href="/favicon.svg" type="image/svg+xml">
<link rel="apple-touch-icon" href="/apple-touch-icon.png">

@fonts

@if (config('broadcasting.default') === 'reverb' && filled(config('broadcasting.connections.reverb.key')))
    {{-- read by resources/js/echo.js; host/port/scheme only when browsers must not use the panel's own address --}}
    <meta name="reverb" content="{{ json_encode(array_filter(['key' => config('broadcasting.connections.reverb.key')] + config('mycpanel.reverb_public', []), fn ($v) => filled($v))) }}">
@endif
@vite(['resources/css/app.css', 'resources/js/app.js'])
@fluxAppearance
