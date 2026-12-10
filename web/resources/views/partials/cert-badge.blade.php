{{-- HTTPS state of a site: off, days left, or a renewal problem. --}}
@if (! $site->https)
    <flux:badge size="sm" color="zinc">{{ __('HTTP only') }}</flux:badge>
@else
    @php($days = $site->certDaysLeft())
    <flux:badge size="sm" :color="$site->certColor()" data-test="cert-badge">
        {{ $days === null ? __('HTTPS') : ($days < 0 ? __('HTTPS · expired') : __('HTTPS · :d days', ['d' => $days])) }}{{ $site->hsts ? ' · HSTS' : '' }}{{ collect($site->cert_names ?? [])->contains('*.'.$site->domain) ? ' · '.__('wildcard') : '' }}{{ $site->certUploaded() ? ' · '.__('uploaded') : '' }}
    </flux:badge>
    @if ($site->cert_error)
        <div class="mt-1 max-w-md text-xs text-red-600">{{ __('Renewal failing: :e', ['e' => \Illuminate\Support\Str::limit($site->cert_error, 160)]) }}</div>
    @elseif ($site->certUploaded() && $days !== null && $days < 30)
        <div class="mt-1 max-w-md text-xs text-amber-600">{{ __('Uploaded certificate: upload a new one before it expires.') }}</div>
    @endif
@endif
