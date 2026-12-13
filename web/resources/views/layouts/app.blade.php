<x-layouts::app.sidebar :title="$title ?? null">
    <flux:main class="rise">
        {{ $slot }}
    </flux:main>
</x-layouts::app.sidebar>
