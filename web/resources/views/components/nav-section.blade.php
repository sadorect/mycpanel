@props(['key', 'heading', 'open' => false, 'alerts' => null])

<div class="mt-2" data-nav-section="{{ $key }}">
    <button
        type="button"
        data-nav-toggle
        aria-expanded="{{ $open ? 'true' : 'false' }}"
        aria-controls="nav-{{ $key }}"
        class="group/toggle flex h-8 w-full cursor-pointer items-center justify-between gap-2 rounded-lg px-3 text-sm font-medium text-zinc-500 in-data-flux-sidebar-on-mobile:h-10 hover:bg-zinc-800/5 hover:text-zinc-800 dark:text-zinc-400 dark:hover:bg-white/[7%] dark:hover:text-white"
    >
        <span class="truncate">{{ $heading }}</span>
        <span class="flex items-center gap-2">
            @if ($alerts)
                <x-nav-alerts :alerts="$alerts" class="group-aria-expanded/toggle:hidden" />
            @endif
            <flux:icon.chevron-down class="size-3! -rotate-90 transition-transform group-aria-expanded/toggle:rotate-0 rtl:rotate-90 rtl:group-aria-expanded/toggle:rotate-0" />
        </span>
    </button>
    <div id="nav-{{ $key }}" class="flex flex-col" @if (! $open) hidden @endif>
        {{ $slot }}
    </div>
</div>
