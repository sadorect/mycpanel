@props(['alerts'])

{{-- nav.js keeps the number and colour up to date --}}
<span
    data-nav-alerts
    data-critical="{{ $alerts['critical'] ? 1 : 0 }}"
    @if (! $alerts['open']) hidden @endif
    {{ $attributes->class('rounded-md bg-amber-400/25 px-1.5 py-0.5 text-xs leading-none font-medium text-amber-700 data-[critical="1"]:bg-red-400/25 data-[critical="1"]:text-red-700 dark:text-amber-200 dark:data-[critical="1"]:text-red-200') }}
>{{ $alerts['open'] }}</span>
