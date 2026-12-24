@props(['route', 'icon', 'label', 'alerts' => null])

<flux:sidebar.item :icon="$icon" :href="route($route)" :current="request()->routeIs($route)" :aria-current="request()->routeIs($route) ? 'page' : null" :data-nav-item="$route" wire:navigate>
    <span class="flex items-center justify-between gap-2">
        <span class="truncate">{{ $label }}</span>
        @if ($alerts)
            <x-nav-alerts :alerts="$alerts" />
        @endif
    </span>
</flux:sidebar.item>
