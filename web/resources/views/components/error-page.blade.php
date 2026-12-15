{{-- An error page. Signed-in users get it inside the admin area (sidebar, header); everyone else, and the
     errors that may come from the database or the server itself (500, 503...), get it on its own. --}}
@props([
    'code',
    'title',
    'message',
])

@php
    $inApp = auth()->check() && in_array((int) $code, [403, 404, 429], true);
    $icon = match ((int) $code) {
        403, 401 => 'lock-closed',
        404 => 'map',
        419 => 'clock',
        429 => 'hand-raised',
        503 => 'wrench-screwdriver',
        default => 'exclamation-triangle',
    };
@endphp

@if ($inApp)
    <x-layouts::app :title="$title">
        <div class="mx-auto flex min-h-[60vh] w-full max-w-xl flex-col items-center justify-center gap-5 py-10 text-center">
            @include('errors.partials.body')
        </div>
    </x-layouts::app>
@else
    <x-layouts::auth.simple :title="$title">
        <div class="flex flex-col items-center gap-5 text-center">
            @include('errors.partials.body')
        </div>
    </x-layouts::auth.simple>
@endif
