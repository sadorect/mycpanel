{{-- A page's title: the section's icon on a gradient tile, the title, an optional subtitle. --}}
@props([
    'icon' => 'squares-2x2',
    'title',
    'subtitle' => null,
    'headingClass' => '',
])

<div {{ $attributes->class('flex min-w-0 items-center gap-3') }}>
    <span class="brand-gradient flex size-10 shrink-0 items-center justify-center rounded-xl text-white shadow-sm shadow-indigo-500/30 sm:size-11">
        <flux:icon :icon="$icon" class="size-5 sm:size-6" />
    </span>
    <div class="min-w-0">
        <flux:heading size="xl" level="1" :class="trim('truncate '.$headingClass)">{{ $title }}</flux:heading>
        @if ($subtitle)
            <flux:text size="sm" class="truncate">{{ $subtitle }}</flux:text>
        @endif
    </div>
</div>
