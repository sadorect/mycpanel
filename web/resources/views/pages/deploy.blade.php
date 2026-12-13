<?php

use App\Livewire\Concerns\ExplainsErrors;
use App\Audit\AuditLogger;
use App\Enums\DomainStatus;
use App\Hosting\Deploys;
use App\Models\Deployment;
use App\Models\Domain;
use App\Models\SiteDeploy;
use App\Models\WordPressInstall;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Flux\Flux;
use Illuminate\Support\Facades\Auth;
use Illuminate\Support\Str;
use Livewire\Attributes\Title;
use Livewire\Attributes\Url;
use Livewire\Component;

/**
 * Publishing a site from a Git repository: the agent fetches the branch
 * with the site's deploy key, builds it as the site's account in a new
 * release folder and switches public_html to it only when the build (and
 * the optional health check) succeeds. Earlier releases can be made live
 * again.
 */
new #[Title('Git deploy')] class extends Component {
    use ExplainsErrors;

    #[Url]
    public string $site = '';

    public bool $editing = false;
    public string $preset = 'laravel';
    public string $repo = '';
    public string $branch = 'main';
    public string $buildScript = '';
    public string $sharedText = '';
    public int $keepReleases = 5;
    public int $buildTimeout = 20;
    public string $healthPath = '';
    public bool $autoDeploy = true;

    public ?string $error = null;
    public bool $showSecret = false;

    public ?int $logFor = null;
    public string $logText = '';
    public int $logOffset = 0;

    public ?string $activating = null;
    public ?array $disablePreview = null;
    public string $confirmDomain = '';

    /** @return list<string> */
    public function sites(): array
    {
        $q = Domain::query();
        if (! Auth::user()->isAdmin()) {
            $q->where('owner_id', Auth::id());
        }

        return $q->orderBy('domain')->pluck('domain')->all();
    }

    public function mount(): void
    {
        $sites = $this->sites();
        if (! in_array($this->site, $sites, true)) {
            $this->site = $sites[0] ?? '';
        }
    }

    public function updatedSite(): void
    {
        $this->editing = false;
        $this->error = null;
        $this->showSecret = false;
    }

    private function authorizeSite(): Domain
    {
        abort_unless($this->site !== '' && in_array($this->site, $this->sites(), true), 403);

        return Domain::with('deploy', 'owner')->where('domain', $this->site)->firstOrFail();
    }

    private function activeSite(): ?Domain
    {
        $d = $this->authorizeSite();
        if ($d->status !== DomainStatus::Active) {
            $this->error = __('The site is not active.');

            return null;
        }

        return $d;
    }

    private function agent(): AgentClient
    {
        return app(AgentClient::class);
    }

    private function fail(AgentException $e): void
    {
        if (! $e->isPermanent()) {
            report($e);
        }
        $this->error = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');
    }

    private function audit(Domain $d, string $event, array $meta = []): void
    {
        AuditLogger::record($event, $d->owner, ['domain' => $d->domain] + $meta);
    }

    // ---- settings

    public function edit(): void
    {
        $d = $this->authorizeSite();
        $this->resetErrorBag();
        $this->error = null;
        $c = $d->deploy;
        if ($c) {
            $this->repo = $c->repo;
            $this->branch = $c->branch;
            $this->buildScript = (string) $c->build_script;
            $this->sharedText = implode("\n", $c->shared ?? []);
            $this->keepReleases = $c->keep_releases;
            $this->buildTimeout = $c->build_timeout;
            $this->healthPath = (string) $c->health_path;
            $this->autoDeploy = $c->auto_deploy;
            $this->preset = 'custom';
        } else {
            $this->repo = '';
            $this->branch = 'main';
            $this->keepReleases = 5;
            $this->buildTimeout = 20;
            $this->autoDeploy = true;
            $this->preset = $d->php_version ? 'laravel' : 'static';
            $this->updatedPreset();
        }
        $this->editing = true;
    }

    public function updatedPreset(): void
    {
        $p = SiteDeploy::PRESETS[$this->preset] ?? null;
        if ($p) {
            $this->buildScript = $p['script'];
            $this->sharedText = implode("\n", $p['shared']);
            $this->healthPath = $p['health'];
        }
    }

    public function cancel(): void
    {
        $this->editing = false;
        $this->resetErrorBag();
    }

    public function save(): void
    {
        $d = $this->activeSite();
        if (! $d) {
            return;
        }
        $this->error = null;
        $this->repo = trim($this->repo);
        $this->branch = trim($this->branch);
        $this->healthPath = trim($this->healthPath);
        $this->validate([
            'repo' => ['required', 'string', 'max:500', 'regex:#^(git@[A-Za-z0-9.-]+:|ssh://|https://)[^\s\'"\\\\`$;|&<>]+$#'],
            'branch' => ['required', 'string', 'max:200', 'regex:#^[A-Za-z0-9._/+-]+$#', 'not_regex:#(^[-/]|\.\.|/$|\.lock$)#'],
            'buildScript' => ['nullable', 'string', 'max:20000'],
            'sharedText' => ['nullable', 'string', 'max:5000'],
            'keepReleases' => ['required', 'integer', 'min:2', 'max:30'],
            'buildTimeout' => ['required', 'integer', 'min:1', 'max:120'],
            'healthPath' => ['nullable', 'string', 'max:200', 'regex:#^/[A-Za-z0-9._~/?&=%+-]*$#'],
        ], [
            'repo.regex' => __('Use git@host:owner/repo.git, an ssh:// or an https:// address.'),
            'healthPath.regex' => __('A path on the site, starting with / (like /up).'),
        ]);
        $shared = [];
        foreach (preg_split('/\R/', $this->sharedText) as $i => $line) {
            $line = trim($line);
            if ($line === '') {
                continue;
            }
            if (! preg_match('#^[A-Za-z0-9._@+-]+(/[A-Za-z0-9._@+-]+)*/?$#', $line) || preg_match('#(^|/)(\.|\.\.|\.git)(/|$)#', $line)) {
                $this->addError('sharedText', __('Line :n: a path inside the repository, like .env or storage/.', ['n' => $i + 1]));

                return;
            }
            $shared[] = $line;
        }
        $values = ['repo' => $this->repo, 'branch' => $this->branch, 'build_script' => str_replace("\r\n", "\n", $this->buildScript),
            'shared' => array_values(array_unique($shared)), 'keep_releases' => $this->keepReleases, 'build_timeout' => $this->buildTimeout,
            'health_path' => $this->healthPath ?: null, 'auto_deploy' => $this->autoDeploy];

        $c = $d->deploy;
        if ($c) {
            $repoChanged = $c->repo !== $this->repo;
            $c->update($values);
            $this->audit($d, 'deploy.updated', ['repo' => SiteDeploy::displayRepo($this->repo), 'branch' => $this->branch, 'auto' => $this->autoDeploy]);
            if ($repoChanged) {
                $c->forceFill(['host_keys' => null])->save();
            }
            $this->editing = false;
            Flux::toast(variant: 'success', text: __('Deploy settings saved.'));

            return;
        }
        if (WordPressInstall::where('domain_id', $d->id)->where('status', 'done')->exists()) {
            $this->error = __('WordPress was installed in this site: deploying from Git would replace it.');

            return;
        }
        try {
            $key = $this->agent()->deployKey($d->domain);
        } catch (AgentException $e) {
            $this->fail($e);

            return;
        }
        $c = SiteDeploy::create(['domain_id' => $d->id] + $values);
        $c->forceFill(['public_key' => $key['public_key'] ?? null, 'key_fingerprint' => $key['fingerprint'] ?? null])->save();
        $this->audit($d, 'deploy.configured', ['repo' => SiteDeploy::displayRepo($this->repo), 'branch' => $this->branch, 'auto' => $this->autoDeploy]);
        $this->editing = false;
        Flux::toast(variant: 'success', text: __('Saved. Add the deploy key to the repository, then check access.'));
    }

    public function checkAccess(): void
    {
        $d = $this->activeSite();
        if (! $d || ! $d->deploy) {
            return;
        }
        $this->error = null;
        try {
            $res = $this->agent()->deployCheck($d->domain, $d->deploy->repo, $d->deploy->branch);
        } catch (AgentException $e) {
            $this->fail($e);

            return;
        }
        if (! empty($res['host_keys'])) {
            $d->deploy->forceFill(['host_keys' => $res['host_keys']])->save();
        }
        Flux::toast(variant: 'success', text: __('The site can read :b (newest commit :c).', ['b' => $d->deploy->branch, 'c' => substr($res['commit'] ?? '', 0, 12)]));
    }

    public function forgetHost(): void
    {
        $d = $this->activeSite();
        if (! $d || ! $d->deploy) {
            return;
        }
        try {
            $this->agent()->deployForgetHost($d->domain, $d->deploy->repo);
        } catch (AgentException $e) {
            $this->fail($e);

            return;
        }
        $d->deploy->forceFill(['host_keys' => null])->save();
        $this->audit($d, 'deploy.host_key_forgotten');
        Flux::toast(text: __('The host keys were forgotten; the next connection pins the current ones.'));
    }

    public function rotateKey(): void
    {
        $d = $this->activeSite();
        if (! $d || ! $d->deploy) {
            return;
        }
        try {
            $key = $this->agent()->deployKey($d->domain, rotate: true);
        } catch (AgentException $e) {
            $this->fail($e);

            return;
        }
        $d->deploy->forceFill(['public_key' => $key['public_key'] ?? null, 'key_fingerprint' => $key['fingerprint'] ?? null])->save();
        $this->audit($d, 'deploy.key_rotated');
        Flux::toast(variant: 'success', text: __('New deploy key made: replace the old one in the repository.'));
    }

    public function rotateSecret(): void
    {
        $d = $this->authorizeSite();
        if (! $d->deploy) {
            return;
        }
        $d->deploy->forceFill(['webhook_secret' => Str::random(40)])->save();
        $this->audit($d, 'deploy.webhook_secret_rotated');
        $this->showSecret = true;
        Flux::toast(text: __('New webhook secret: update it at your Git host.'));
    }

    public function toggleSecret(): void
    {
        $this->authorizeSite();
        $this->showSecret = ! $this->showSecret;
    }

    // ---- deploys

    public function deployNow(): void
    {
        $d = $this->activeSite();
        if (! $d || ! $d->deploy) {
            return;
        }
        $run = app(Deploys::class)->queue($d, 'manual', Auth::user());
        $this->showLog($run->id);
    }

    public function redeploy(int $id): void
    {
        $d = $this->activeSite();
        if (! $d || ! $d->deploy) {
            return;
        }
        $old = Deployment::where('domain_id', $d->id)->whereNotNull('commit')->findOrFail($id);
        $run = app(Deploys::class)->queue($d, 'manual', Auth::user(), $old->commit);
        $this->showLog($run->id);
    }

    public function showLog(int $id): void
    {
        $d = $this->authorizeSite();
        abort_unless(Deployment::where('domain_id', $d->id)->whereKey($id)->exists(), 404);
        $this->logFor = $id;
        $this->logText = '';
        $this->logOffset = 0;
        $this->refreshLog();
        Flux::modal('deploy-log')->show();
    }

    public function refreshLog(): void
    {
        $d = $this->authorizeSite();
        if (! $this->logFor) {
            return;
        }
        $run = Deployment::where('domain_id', $d->id)->find($this->logFor);
        if (! $run || $run->status === 'queued') {
            return;
        }
        try {
            $res = $this->agent()->deployStatus($d->domain, $run->id, $this->logOffset);
        } catch (AgentException $e) {
            if ($e->getCode() !== 404 && $this->logText === '') {
                $this->logText = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');
            }

            return;
        }
        $this->logText = mb_substr($this->logText.($res['log'] ?? ''), -400000);
        $this->logOffset = (int) ($res['next_offset'] ?? $this->logOffset);
    }

    public function closeLog(): void
    {
        $this->logFor = null;
        $this->logText = '';
    }

    // ---- releases

    public function confirmActivate(string $release): void
    {
        $this->authorizeSite();
        $this->activating = $release;
        $this->error = null;
        Flux::modal('activate-release')->show();
    }

    public function activate(): void
    {
        $d = $this->activeSite();
        if (! $d || ! $d->deploy || ! $this->activating) {
            return;
        }
        try {
            $res = $this->agent()->deployActivate($d->domain, $this->activating);
        } catch (AgentException $e) {
            Flux::modal('activate-release')->close();
            $this->fail($e);

            return;
        }
        $this->audit($d, 'deploy.release_activated', ['release' => $this->activating, 'previous' => $res['previous'] ?? null]);
        Flux::modal('activate-release')->close();
        Flux::toast(variant: 'success', text: __(':r is live.', ['r' => $this->activating]));
        foreach ($res['warnings'] ?? [] as $w) {
            $this->error = $w;
        }
        $this->activating = null;
    }

    public function confirmDisable(): void
    {
        $d = $this->activeSite();
        if (! $d || ! $d->deploy) {
            return;
        }
        $this->confirmDomain = '';
        $this->resetErrorBag();
        try {
            $this->disablePreview = $this->agent()->deployDisable($d->domain, dryRun: true);
        } catch (AgentException $e) {
            $this->fail($e);

            return;
        }
        Flux::modal('disable-deploy')->show();
    }

    public function disable(): void
    {
        $d = $this->activeSite();
        if (! $d || ! $d->deploy) {
            return;
        }
        $this->resetErrorBag();
        if (trim($this->confirmDomain) !== $d->domain) {
            $this->addError('confirmDomain', __('Type :d to confirm.', ['d' => $d->domain]));

            return;
        }
        if (Deployment::where('domain_id', $d->id)->whereIn('status', ['queued', 'running'])->exists()) {
            $this->addError('confirmDomain', __('A deploy is queued or running: wait for it to finish.'));

            return;
        }
        try {
            $res = $this->agent()->deployDisable($d->domain);
        } catch (AgentException $e) {
            Flux::modal('disable-deploy')->close();
            $this->fail($e);

            return;
        }
        $d->deploy->delete();
        $this->audit($d, 'deploy.disabled', ['kept_release' => $res['release'] ?? null]);
        Flux::modal('disable-deploy')->close();
        $this->disablePreview = null;
        Flux::toast(variant: 'success', text: __('Git deploys are off. The live release is the site\'s public_html again.'));
    }

    public function with(): array
    {
        $domain = null;
        $deployments = collect();
        $releases = [];
        $agentError = null;
        if ($this->site !== '') {
            $domain = $this->authorizeSite();
            if ($domain->deploy) {
                $deployments = Deployment::with('requester')->where('domain_id', $domain->id)->latest('id')->limit(15)->get();
                try {
                    $releases = $this->agent()->deployReleases($domain->domain);
                } catch (AgentException $e) {
                    if ($e->getCode() !== 503) {
                        report($e);
                    }
                    $agentError = $e->getCode() === 503 ? __('Git deploys are not enabled on the agent (start it with --deploy).') : __('The host agent is not reachable.');
                }
            }
        }
        $logRun = $this->logFor ? $deployments->firstWhere('id', $this->logFor) ?? Deployment::find($this->logFor) : null;

        return [
            'siteList' => $this->sites(),
            'domain' => $domain,
            'config' => $domain?->deploy,
            'deployments' => $deployments,
            'releases' => $releases,
            'agentError' => $agentError,
            'busy' => $deployments->contains(fn (Deployment $r) => $r->isActive()),
            'logRun' => $logRun,
        ];
    }

    /** @return array{0: string, 1: string} label and badge colour */
    public static function badge(Deployment $r): array
    {
        return match ($r->status) {
            'queued' => [__('Queued'), 'zinc'],
            'running' => [__('Running'), 'blue'],
            'succeeded' => [__('Live'), 'green'],
            'interrupted' => [__('Interrupted'), 'amber'],
            default => [$r->rolled_back ? __('Rolled back') : __('Failed'), 'red'],
        };
    }
};
?>

<div class="flex h-full w-full flex-1 flex-col gap-4" @if ($busy) wire:poll.4s @endif>
    <x-page-header icon="rocket-launch" :title="__('Git deploy')" />
    @if (! $siteList)
        <flux:text>{{ __('You have no sites yet.') }}</flux:text>
    @else
        @if (count($siteList) > 1)
            <flux:select wire:model.live="site" :label="__('Site')" class="max-w-xs">
                @foreach ($siteList as $s)
                    <flux:select.option :value="$s">{{ $s }}</flux:select.option>
                @endforeach
            </flux:select>
        @endif
        <flux:text size="sm">{{ __('Publish :site from a Git repository. Each deploy builds into a new folder as the site\'s account; the site switches to it only when the build succeeds, and you can go back to an earlier release.', ['site' => $site]) }}</flux:text>
        @if ($agentError)
            <flux:callout variant="warning" icon="exclamation-triangle">{{ $agentError }}</flux:callout>
        @endif
        @if ($error)
            <flux:callout variant="danger" icon="exclamation-triangle"><pre class="whitespace-pre-wrap text-xs">{{ $error }}</pre></flux:callout>
        @endif

        @if ($editing)
            <form wire:submit="save" class="max-w-3xl space-y-4 rounded-lg border border-zinc-200 p-4 dark:border-zinc-700">
                <flux:heading size="lg">{{ $config ? __('Deploy settings') : __('Set up Git deploys') }}</flux:heading>
                <div class="grid grid-cols-3 gap-3">
                    <div class="col-span-2">
                        <flux:input wire:model="repo" :label="__('Repository')" placeholder="git@github.com:you/site.git" />
                    </div>
                    <flux:input wire:model="branch" :label="__('Branch')" placeholder="main" />
                </div>
                <flux:select wire:model.live="preset" :label="__('Kind of project')" class="max-w-xs">
                    <flux:select.option value="laravel">{{ __('Laravel') }}</flux:select.option>
                    <flux:select.option value="node">{{ __('Node (build step)') }}</flux:select.option>
                    <flux:select.option value="static">{{ __('Static files') }}</flux:select.option>
                    <flux:select.option value="custom">{{ __('Custom') }}</flux:select.option>
                </flux:select>
                @if ($preset === 'laravel' && $domain && $domain->web_dir !== 'public')
                    <flux:callout variant="warning" icon="information-circle">{{ __('Laravel serves its public/ folder: set the site\'s web folder to "public" under My sites > Settings.') }}</flux:callout>
                @endif
                <flux:textarea wire:model="buildScript" rows="5" class="font-mono text-xs" :label="__('Build commands')"
                    :description="__('Run with sh -e in the new release, one per line, as the site\'s account. php is the site\'s PHP version. Leave empty to only copy the files.')" />
                <flux:textarea wire:model="sharedText" rows="3" class="font-mono text-xs" :label="__('Shared files and folders')"
                    :description="__('Kept across releases in deploy/shared (one per line; folders end with /). The first deploy takes them from the repository if it has them.')" />
                <div class="grid grid-cols-3 gap-3">
                    <flux:input type="number" wire:model="keepReleases" min="2" max="30" :label="__('Releases to keep')" />
                    <flux:input type="number" wire:model="buildTimeout" min="1" max="120" :label="__('Build time limit (minutes)')" />
                    <flux:input wire:model="healthPath" :label="__('Health check path')" placeholder="/up"
                        :description="__('Asked after the switch; an error answer (5xx) puts the previous release back. Empty: no check.')" />
                </div>
                <flux:switch wire:model="autoDeploy" :label="__('Deploy automatically when the branch is pushed (webhook)')" />
                <div class="flex gap-2">
                    <flux:button type="submit" variant="primary">{{ __('Save') }}</flux:button>
                    <flux:button wire:click="cancel">{{ __('Cancel') }}</flux:button>
                </div>
            </form>
        @elseif (! $config)
            <div>
                <flux:button variant="primary" icon="plus" wire:click="edit">{{ __('Set up Git deploys') }}</flux:button>
            </div>
        @else
            <div class="grid gap-4 lg:grid-cols-2">
                <div class="space-y-2 rounded-lg border border-zinc-200 p-4 dark:border-zinc-700">
                    <flux:heading>{{ __('Repository') }}</flux:heading>
                    <div class="font-mono text-sm" data-test="repo">{{ SiteDeploy::displayRepo($config->repo) }} <span class="text-zinc-500">({{ $config->branch }})</span></div>
                    <flux:text size="sm">
                        {{ $config->build_script ? trans_choice(':n build command|:n build commands', count(array_filter(explode("\n", $config->build_script), 'trim')), ['n' => count(array_filter(explode("\n", $config->build_script), 'trim'))]) : __('No build commands') }}
                        · {{ __('keeps :n releases', ['n' => $config->keep_releases]) }}
                        @if ($config->health_path) · {{ __('checks :p', ['p' => $config->health_path]) }} @endif
                    </flux:text>
                    <div class="flex flex-wrap gap-2 pt-1">
                        <flux:button variant="primary" icon="rocket-launch" wire:click="deployNow" :disabled="$busy">{{ $busy ? __('Deploying…') : __('Deploy now') }}</flux:button>
                        <flux:button wire:click="checkAccess">{{ __('Check access') }}</flux:button>
                        <flux:button wire:click="edit">{{ __('Settings') }}</flux:button>
                        <flux:button variant="danger" wire:click="confirmDisable">{{ __('Turn off') }}</flux:button>
                    </div>
                    @if ($config->host_keys)
                        <div class="pt-2 text-xs text-zinc-500">
                            {{ __('Pinned host keys:') }}
                            @foreach ($config->host_keys as $k)
                                <div class="font-mono">{{ $k }}</div>
                            @endforeach
                            <flux:button size="xs" variant="ghost" wire:click="forgetHost" class="mt-1">{{ __('Forget host keys') }}</flux:button>
                        </div>
                    @endif
                </div>
                <div class="space-y-3 rounded-lg border border-zinc-200 p-4 dark:border-zinc-700">
                    <div>
                        <flux:heading>{{ __('Deploy key') }}</flux:heading>
                        <flux:text size="sm">{{ __('Add it to the repository as a read-only deploy key (GitHub: Settings > Deploy keys; GitLab: Settings > Repository > Deploy keys).') }}</flux:text>
                        <flux:input readonly copyable :value="$config->public_key" class="mt-1 font-mono text-xs" data-test="public-key" />
                        <div class="mt-1 flex items-center gap-2 text-xs text-zinc-500">
                            <span class="font-mono">{{ $config->key_fingerprint }}</span>
                            <flux:button size="xs" variant="ghost" wire:click="rotateKey" wire:confirm="{{ __('Make a new key? The old one stops working here at once.') }}">{{ __('New key') }}</flux:button>
                        </div>
                    </div>
                    <div>
                        <flux:heading>{{ __('Webhook') }} <flux:badge size="sm" :color="$config->auto_deploy ? 'green' : 'zinc'">{{ $config->auto_deploy ? __('on') : __('off') }}</flux:badge></flux:heading>
                        <flux:text size="sm">{{ __('Content type application/json, push events. GitHub, Gitea and Forgejo sign with the secret; GitLab sends it as the token.') }}</flux:text>
                        <flux:input readonly copyable :value="$config->webhookUrl()" :label="__('Payload URL')" class="mt-1 font-mono text-xs" />
                        <div class="mt-2 flex items-end gap-2">
                            <div class="flex-1">
                                @if ($showSecret)
                                    <flux:input readonly copyable :value="$config->webhook_secret" :label="__('Secret')" class="font-mono text-xs" />
                                @else
                                    <flux:input readonly value="••••••••••••••••" :label="__('Secret')" class="font-mono text-xs" />
                                @endif
                            </div>
                            <flux:button size="sm" wire:click="toggleSecret">{{ $showSecret ? __('Hide') : __('Show') }}</flux:button>
                            <flux:button size="sm" wire:click="rotateSecret" wire:confirm="{{ __('Make a new secret? Pushes are refused until you update it at your Git host.') }}">{{ __('New secret') }}</flux:button>
                        </div>
                    </div>
                </div>
            </div>

            <flux:heading size="lg">{{ __('Deploys') }}</flux:heading>
            <flux:table>
                <flux:table.columns>
                    <flux:table.column>{{ __('State') }}</flux:table.column>
                    <flux:table.column>{{ __('Commit') }}</flux:table.column>
                    <flux:table.column>{{ __('Started by') }}</flux:table.column>
                    <flux:table.column>{{ __('When') }}</flux:table.column>
                    <flux:table.column></flux:table.column>
                </flux:table.columns>
                <flux:table.rows>
                    @forelse ($deployments as $r)
                        @php([$label, $color] = $this::badge($r))
                        <flux:table.row :key="'d'.$r->id" data-test="deployment">
                            <flux:table.cell>
                                <flux:badge size="sm" :color="$color">{{ $label }}</flux:badge>
                                @if ($r->error)
                                    <div class="max-w-md truncate text-xs text-red-600" title="{{ $r->error }}">{{ $r->error }}</div>
                                @endif
                            </flux:table.cell>
                            <flux:table.cell class="text-xs">
                                @if ($r->commit)
                                    <span class="font-mono">{{ substr($r->commit, 0, 7) }}</span> {{ Str::limit($r->message, 60) }}
                                @else
                                    <span class="text-zinc-500">{{ $r->branch }}</span>
                                @endif
                            </flux:table.cell>
                            <flux:table.cell class="text-xs">
                                {{ match ($r->trigger) { 'webhook' => __('push'), 'api' => __('API'), 'redeploy' => __('redeploy'), default => __('manual') } }}
                                @if ($r->requester) <span class="text-zinc-500">· {{ $r->requester->name }}</span> @endif
                            </flux:table.cell>
                            <flux:table.cell class="text-xs">
                                {{ $r->created_at->diffForHumans() }}
                                @if ($r->started_at && $r->finished_at)
                                    <div class="text-zinc-500">{{ __(':s s', ['s' => (int) $r->started_at->diffInSeconds($r->finished_at, true)]) }}</div>
                                @endif
                            </flux:table.cell>
                            <flux:table.cell>
                                <div class="flex justify-end gap-1">
                                    <flux:button size="sm" icon="document-text" wire:click="showLog({{ $r->id }})">{{ __('Log') }}</flux:button>
                                    @if (in_array($r->status, ['failed', 'interrupted'], true) && $this->aiEnabled())
                                        <flux:button size="sm" icon="sparkles" wire:click="explainError('deploy', '{{ $r->id }}')" data-test="explain-deploy">{{ __('Explain') }}</flux:button>
                                    @endif
                                    @if ($r->commit && ! $r->isActive())
                                        <flux:button size="sm" wire:click="redeploy({{ $r->id }})" :disabled="$busy">{{ __('Deploy again') }}</flux:button>
                                    @endif
                                </div>
                            </flux:table.cell>
                        </flux:table.row>
                    @empty
                        <flux:table.row>
                            <flux:table.cell colspan="5">{{ __('No deploys yet.') }}</flux:table.cell>
                        </flux:table.row>
                    @endforelse
                </flux:table.rows>
            </flux:table>

            <flux:heading size="lg">{{ __('Releases') }}</flux:heading>
            <flux:table>
                <flux:table.columns>
                    <flux:table.column>{{ __('Release') }}</flux:table.column>
                    <flux:table.column>{{ __('Commit') }}</flux:table.column>
                    <flux:table.column>{{ __('Made') }}</flux:table.column>
                    <flux:table.column></flux:table.column>
                </flux:table.columns>
                <flux:table.rows>
                    @forelse ($releases as $rel)
                        <flux:table.row :key="'r'.$rel['name']" data-test="release">
                            <flux:table.cell class="font-mono text-xs">
                                {{ $rel['name'] }}
                                @if ($rel['current']) <flux:badge size="sm" color="green">{{ __('live') }}</flux:badge> @endif
                            </flux:table.cell>
                            <flux:table.cell class="text-xs">
                                @if ($rel['commit'] ?? '')
                                    <span class="font-mono">{{ substr($rel['commit'], 0, 7) }}</span>
                                @endif
                                {{ Str::limit($rel['message'] ?? '', 60) }}
                            </flux:table.cell>
                            <flux:table.cell class="text-xs">{{ \Illuminate\Support\Carbon::parse($rel['created'])->diffForHumans() }}</flux:table.cell>
                            <flux:table.cell>
                                <div class="flex justify-end">
                                    @unless ($rel['current'])
                                        <flux:button size="sm" wire:click="confirmActivate('{{ $rel['name'] }}')" :disabled="$busy">{{ __('Make live') }}</flux:button>
                                    @endunless
                                </div>
                            </flux:table.cell>
                        </flux:table.row>
                    @empty
                        <flux:table.row>
                            <flux:table.cell colspan="4">{{ __('No releases yet: the first deploy makes one.') }}</flux:table.cell>
                        </flux:table.row>
                    @endforelse
                </flux:table.rows>
            </flux:table>
        @endif
    @endif

    <flux:modal name="deploy-log" class="w-full max-w-4xl" wire:close="closeLog">
        <div class="space-y-3" @if ($logRun && $logRun->isActive()) wire:poll.2s="refreshLog" @endif>
            <flux:heading size="lg">{{ __('Deploy :n', ['n' => $logFor]) }}
                @if ($logRun)
                    @php([$label, $color] = $this::badge($logRun))
                    <flux:badge size="sm" :color="$color">{{ $label }}</flux:badge>
                @endif
            </flux:heading>
            @if ($logRun?->error)
                <flux:callout variant="danger" icon="exclamation-triangle"><pre class="whitespace-pre-wrap text-xs">{{ $logRun->error }}</pre></flux:callout>
            @endif
            @foreach ($logRun?->warnings ?? [] as $w)
                <flux:callout variant="warning" icon="exclamation-triangle">{{ $w }}</flux:callout>
            @endforeach
            <pre class="max-h-[60vh] overflow-auto whitespace-pre-wrap rounded bg-zinc-950 p-3 font-mono text-xs text-zinc-100" data-test="deploy-log">{{ $logText !== '' ? $logText : ($logRun?->status === 'queued' ? __('Waiting to start…') : '') }}</pre>
        </div>
    </flux:modal>

    <flux:modal name="activate-release" class="max-w-lg">
        <div class="space-y-4">
            <flux:heading size="lg">{{ __('Make :r live?', ['r' => $activating]) }}</flux:heading>
            <flux:text>{{ __('The site switches to this release at once; PHP is reloaded and the site\'s apps restart. Database migrations are not undone.') }}</flux:text>
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button>{{ __('Cancel') }}</flux:button></flux:modal.close>
                <flux:button variant="primary" wire:click="activate">{{ __('Make live') }}</flux:button>
            </div>
        </div>
    </flux:modal>

    <flux:modal name="disable-deploy" class="max-w-lg">
        <form wire:submit="disable" class="space-y-4">
            <flux:heading size="lg">{{ __('Turn off Git deploys?') }}</flux:heading>
            @if ($disablePreview)
                <flux:text>
                    @if ($disablePreview['release'] ?? '')
                        {{ __('The live release (:r) becomes the site\'s public_html folder, with its shared files moved back in. The site keeps working.', ['r' => $disablePreview['release']]) }}
                    @else
                        {{ __('No release is live; the site\'s files are not changed.') }}
                    @endif
                </flux:text>
                <flux:text>{{ __('Removed for good:') }}</flux:text>
                <ul class="list-disc pl-5 text-sm">
                    @foreach ($disablePreview['removed'] ?? [] as $item)
                        <li class="font-mono text-xs">{{ $item }}</li>
                    @endforeach
                </ul>
            @endif
            <flux:input wire:model="confirmDomain" :label="__('Type :d to confirm', ['d' => $site])" />
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button>{{ __('Cancel') }}</flux:button></flux:modal.close>
                <flux:button type="submit" variant="danger">{{ __('Turn off') }}</flux:button>
            </div>
        </form>
    </flux:modal>
    @include('partials.explain-modal')
</div>
