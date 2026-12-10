<?php

use App\Enums\DatabaseStatus;
use App\Livewire\Concerns\RevealsDatabasePasswords;
use App\Models\Domain;
use App\Models\HostedDatabase;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Support\Facades\Auth;
use Illuminate\Support\Facades\Cache;
use Livewire\Attributes\Title;
use Livewire\Component;

new #[Title('My sites')] class extends Component {
    use RevealsDatabasePasswords;

    /** Owners reset their own database passwords (after confirming their account password). */
    public function resetPassword(int $id): mixed
    {
        $db = HostedDatabase::where('owner_id', Auth::id())->findOrFail($id);
        abort_unless($db->status === DatabaseStatus::Active, 422);

        return $this->resetPasswordFor($db, route('sites'));
    }

    public function with(): array
    {
        $databases = HostedDatabase::where('owner_id', Auth::id())->orderBy('name')->get();
        $sizes = $databases->isEmpty() ? [] : Cache::remember('agent.db_list', 60, function () {
            try {
                return collect(app(AgentClient::class)->databases())->mapWithKeys(fn ($d) => [$d['engine'].':'.$d['name'] => $d['size_bytes'] ?? null])->all();
            } catch (AgentException $e) {
                report($e);

                return [];
            }
        });

        return [
            'sites' => Domain::where('owner_id', Auth::id())->orderBy('domain')->get(),
            'databases' => $databases,
            'sizes' => $sizes,
        ];
    }
};
?>

<div class="flex h-full w-full flex-1 flex-col gap-4">
    <flux:heading size="xl">{{ __('My sites') }}</flux:heading>
    @forelse ($sites as $site)
        <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700" data-test="site">
            <div class="flex items-center justify-between">
                <div class="font-medium">{{ $site->domain }}</div>
                <flux:badge size="sm" :color="$site->status->color()">{{ $site->status->value }}</flux:badge>
            </div>
            <flux:text size="sm" class="mt-1">{{ __('Files: :path', ['path' => $site->docRoot()]) }}</flux:text>
            <div class="mt-1">@include('partials.cert-badge', ['site' => $site])</div>
            <flux:text size="sm">{{ $site->php_version ? __('PHP :v (runs as :user)', ['v' => $site->php_version, 'user' => $site->system_user]) : __('Static site (no PHP)') }}</flux:text>
        </div>
    @empty
        <flux:text>{{ __('You have no sites yet. An administrator can create one for you.') }}</flux:text>
    @endforelse

    @if ($databases->isNotEmpty())
        <flux:heading size="lg" class="mt-4">{{ __('Databases') }}</flux:heading>
        @foreach ($databases as $db)
            @php($size = $sizes[$db->engine.':'.$db->name] ?? null)
            @php($c = $db->connection())
            <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700" data-test="database">
                <div class="flex items-center justify-between">
                    <div class="font-medium">{{ $db->name }} <span class="text-sm text-zinc-500">{{ $db->engineLabel() }}</span></div>
                    <div class="flex items-center gap-2">
                        @if ($size !== null)
                            <flux:text size="sm">{{ \Illuminate\Support\Number::fileSize($size) }}</flux:text>
                        @endif
                        <flux:badge size="sm" :color="$db->status->color()">{{ $db->status->value }}</flux:badge>
                    </div>
                </div>
                <flux:text size="sm" class="mt-1 font-mono">
                    {{ __('host :host · port :port · database :db · user :user', ['host' => $c['host'], 'port' => $c['port'], 'db' => $c['database'], 'user' => $c['username']]) }}
                </flux:text>
                @if ($db->status === \App\Enums\DatabaseStatus::Active)
                    <flux:button size="sm" class="mt-2" wire:click="resetPassword({{ $db->id }})">{{ __('Reset password') }}</flux:button>
                @endif
            </div>
        @endforeach
    @endif

    <x-db-password-modal :revealed="$revealed" />
</div>
