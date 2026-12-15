@if ($inApp)
    <span class="brand-gradient flex size-14 items-center justify-center rounded-2xl text-white shadow-lg shadow-indigo-500/30">
        <flux:icon :icon="$icon" class="size-7" />
    </span>
@endif
<div>
    <p class="brand-text text-6xl font-semibold tracking-tight tabular-nums">{{ $code }}</p>
    <flux:heading size="xl" level="1" class="mt-1">{{ $title }}</flux:heading>
    <flux:text class="mt-2">{{ $message }}</flux:text>
</div>
<div class="flex flex-wrap justify-center gap-2">
    @auth
        <flux:button variant="primary" icon="home" :href="route('dashboard')">{{ __('Back to the dashboard') }}</flux:button>
    @else
        <flux:button variant="primary" icon="arrow-right-end-on-rectangle" :href="route('login')">{{ __('Sign in') }}</flux:button>
    @endauth
    <flux:button icon="arrow-uturn-left" onclick="history.length > 1 ? history.back() : location.assign('/')">{{ __('Go back') }}</flux:button>
</div>
