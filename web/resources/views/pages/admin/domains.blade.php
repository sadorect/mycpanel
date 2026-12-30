<?php

use App\Hosting\PlanLimits;
use App\Audit\AuditLogger;
use App\Enums\DomainStatus;
use App\Jobs\CreateDomain;
use App\Jobs\DeleteDomain;
use App\Jobs\DeleteKeptAccount;
use App\Jobs\UpdateAliases;
use App\Jobs\UpdateDomain;
use App\Jobs\ConfigureHttps;
use App\Services\CertificateSync;
use App\Models\Domain;
use App\Models\KeptAccount;
use App\Models\User;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Flux\Flux;
use Illuminate\Support\Facades\Auth;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Str;
use Illuminate\Validation\Rule;
use Livewire\Attributes\Title;
use Livewire\Component;
use Livewire\WithPagination;

new #[Title('Domains')] class extends Component {
    use WithPagination;

    // Mirrors the agent's rules for fast feedback; the agent remains the authority.
    public const DOMAIN_RE = '/^(?=.{4,253}$)(?!www\.)([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$/';
    public const USER_RE = '/^[a-z][a-z0-9]{2,15}$/';
    public const WEB_DIR_RE = '#^[a-z0-9_-]{1,32}(/[a-z0-9_-]{1,32}){0,3}$#';

    public string $domain = '';
    public string $ownerId = '';
    public string $systemUser = '';
    public bool $userEdited = false;
    public string $php = '';      // '' = static site
    public string $webDir = '';   // '' = public_html itself
    public bool $defaultPage = true; // false = a blank page until something is published

    public ?array $preview = null;
    public ?string $previewError = null;

    public ?int $deletingId = null;
    public bool $removeUser = false;
    public string $confirmText = '';
    public ?array $deletePreview = null;

    public ?int $httpsId = null;
    public bool $httpsEnable = true;
    public bool $httpsHsts = false;
    public bool $httpsWww = true;
    /** http-01 | dns-01 | upload */
    public string $httpsMethod = 'http-01';
    public bool $httpsWildcard = false;
    public bool $httpsMail = false;
    public string $httpsCert = '';
    public string $httpsKey = '';
    public ?array $httpsPreview = null;
    public ?string $httpsError = null;

    public ?int $aliasesId = null;
    /** One alias per line (or separated by spaces or commas). */
    public string $aliasesText = '';
    public ?array $aliasesPreview = null;
    public ?string $aliasesError = null;

    public const MAX_ALIASES = 40;

    public ?int $editingId = null;
    public string $editPhp = '';
    public string $editWebDir = '';
    public ?array $editPreview = null;

    /** Per-site PHP limits (0 = server default). */
    public int $memoryMb = 0;
    public int $uploadMb = 0;
    public int $maxExecSec = 0;
    public int $maxChildren = 0;
    public ?string $editError = null;

    public function mount(): void
    {
        // Most hosted sites run PHP: default to the newest installed version.
        $this->php = (string) (collect($this->phpVersions())->last() ?? '');
    }

    /** Installed PHP-FPM versions (cached briefly; empty if the agent is down). */
    public function phpVersions(): array
    {
        return $this->phpInfo()['versions'] ?? [];
    }

    /** Versions, loaded extensions per version and default limits. */
    public function phpInfo(): array
    {
        return Cache::remember('agent.php_info', 60, function () {
            try {
                return app(AgentClient::class)->phpInfo();
            } catch (AgentException $e) {
                report($e);

                return [];
            }
        });
    }

    private function editedSettings(): ?array
    {
        if ($this->editPhp === '') {
            return null;
        }

        return ['memory_mb' => $this->memoryMb, 'upload_mb' => $this->uploadMb, 'max_execution_sec' => $this->maxExecSec, 'max_children' => $this->maxChildren];
    }

    private function validateEdit(): void
    {
        $this->validate([
            'editPhp' => $this->phpRule(), 'editWebDir' => $this->webDirRule(),
            'memoryMb' => ['integer', function ($a, $v, $fail) { if ($v !== 0 && ($v < 32 || $v > 4096)) { $fail(__('32-4096 MB, or 0 for the default.')); } }],
            'uploadMb' => ['integer', function ($a, $v, $fail) { if ($v !== 0 && ($v < 1 || $v > 2048)) { $fail(__('1-2048 MB, or 0 for the default.')); } }],
            'maxExecSec' => ['integer', function ($a, $v, $fail) { if ($v !== 0 && ($v < 5 || $v > 3600)) { $fail(__('5-3600 seconds, or 0 for the default.')); } }],
            'maxChildren' => ['integer', 'min:0', 'max:200'],
        ]);
    }

    private function phpRule(): array
    {
        return ['nullable', 'string', Rule::in($this->phpVersions())];
    }

    private function webDirRule(): array
    {
        return ['nullable', 'string', 'max:140', 'regex:'.self::WEB_DIR_RE];
    }

    public function updatedDomain(): void
    {
        $this->domain = Str::lower(trim($this->domain));
        $this->preview = null;
        if (! $this->userEdited) {
            $this->systemUser = self::suggestUser($this->domain);
        }
    }

    public function updatedSystemUser(): void
    {
        $this->userEdited = $this->systemUser !== '';
        $this->preview = null;
    }

    public function updatedOwnerId(): void
    {
        $this->preview = null;
    }

    public function updatedPhp(): void
    {
        $this->preview = null;
    }

    public function updatedWebDir(): void
    {
        $this->webDir = trim(Str::lower($this->webDir), " /");
        $this->preview = null;
    }

    public function updatedDefaultPage(): void
    {
        $this->preview = null;
    }

    /** "shop.example.com" -> "shop"; "123.io" -> "s123"; "ab.com" -> "absite". */
    public static function suggestUser(string $domain): string
    {
        $u = preg_replace('/[^a-z0-9]/', '', Str::before($domain, '.'));
        if ($u === '') {
            return '';
        }
        if (! ctype_alpha($u[0])) {
            $u = 's'.$u;
        }
        if (strlen($u) < 3) {
            $u .= 'site';
        }

        return substr($u, 0, 16);
    }

    protected function rules(): array
    {
        return [
            'domain' => ['required', 'string', 'max:253', 'regex:'.self::DOMAIN_RE, Rule::unique('domains', 'domain'), function ($attr, $value, $fail) {
                if ($owner = self::aliasOwner($value)) {
                    $fail(__(':name is an alias of :site; remove it there first.', ['name' => $value, 'site' => $owner]));
                }
            }],
            'ownerId' => ['required', 'integer', Rule::exists('users', 'id')],
            'systemUser' => ['required', 'string', 'regex:'.self::USER_RE, function ($attr, $value, $fail) {
                // One system account must never hold two panel users' files.
                $taken = Domain::where('system_user', $value)->where('owner_id', '!=', (int) $this->ownerId)->exists()
                    || KeptAccount::where('system_user', $value)->where('owner_id', '!=', (int) $this->ownerId)->exists();
                if ($taken) {
                    $fail(__('This system user already belongs to another owner.'));
                }
            }],
            'php' => $this->phpRule(),
            'webDir' => $this->webDirRule(),
        ];
    }

    protected function messages(): array
    {
        return [
            'domain.regex' => __('Enter a lowercase domain like example.com (no www., no IP addresses).'),
            'systemUser.regex' => __('3-16 lowercase letters or digits, starting with a letter.'),
            'php.in' => __('That PHP version is not installed on the server.'),
            'webDir.regex' => __('A relative folder such as "public" (lowercase letters, digits, _ and -, up to 4 levels).'),
            'editPhp.in' => __('That PHP version is not installed on the server.'),
            'editWebDir.regex' => __('A relative folder such as "public" (lowercase letters, digits, _ and -, up to 4 levels).'),
        ];
    }

    public function previewCreate(): void
    {
        $this->authorizeAdmin();
        $this->updatedDomain();
        $this->updatedWebDir();
        $this->validate();

        $this->preview = null;
        $this->previewError = null;
        if ($this->previewError = $this->planRefusal()) {
            return;
        }
        try {
            $this->preview = app(AgentClient::class)->createDomain($this->domain, $this->systemUser, $this->php ?: null, $this->webDir, dryRun: true, blankPage: ! $this->defaultPage);
        } catch (AgentException $e) {
            report($e);
            $this->previewError = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');
        }
    }

    public function create(): void
    {
        $this->authorizeAdmin();
        abort_unless($this->preview !== null, 422, __('Preview the change first.'));
        $this->validate();
        if ($this->previewError = $this->planRefusal()) {
            $this->preview = null;

            return;
        }

        $domain = Domain::create([
            'domain' => $this->domain, 'owner_id' => (int) $this->ownerId, 'system_user' => $this->systemUser,
            'php_version' => $this->php ?: null, 'web_dir' => $this->webDir, 'blank_page' => ! $this->defaultPage,
        ]);
        AuditLogger::record('domain.create_requested', $domain->owner, [
            'domain' => $domain->domain, 'system_user' => $domain->system_user, 'php' => $domain->php_version, 'web_dir' => $domain->web_dir,
        ]);
        CreateDomain::dispatch($domain->id, Auth::id());

        $this->reset('domain', 'ownerId', 'systemUser', 'userEdited', 'webDir', 'defaultPage', 'preview', 'previewError');
        Flux::toast(variant: 'success', text: __('Creating :domain…', ['domain' => $domain->domain]));
    }

    /** The owner's plan may cap their number of sites. */
    private function planRefusal(): ?string
    {
        return app(PlanLimits::class)->refusal(User::find((int) $this->ownerId), 'sites');
    }

    public function retry(int $id): void
    {
        $this->authorizeAdmin();
        $domain = Domain::findOrFail($id);
        abort_unless($domain->status === DomainStatus::Failed, 422);

        $domain->forceFill(['status' => DomainStatus::Pending, 'last_error' => null])->save();
        AuditLogger::record('domain.create_requested', $domain->owner, ['domain' => $domain->domain, 'retry' => true]);
        CreateDomain::dispatch($domain->id, Auth::id());
    }

    /** A failed creation was rolled back on the host, so only the panel record remains. */
    public function discard(int $id): void
    {
        $this->authorizeAdmin();
        $domain = Domain::findOrFail($id);
        abort_unless($domain->status === DomainStatus::Failed, 422);

        AuditLogger::record('domain.discarded', $domain->owner, ['domain' => $domain->domain]);
        $domain->delete();
    }

    public function editSettings(int $id): void
    {
        $this->authorizeAdmin();
        $domain = Domain::findOrFail($id);
        abort_unless($domain->status === DomainStatus::Active, 422);

        $this->editingId = $id;
        $this->editPhp = (string) $domain->php_version;
        $this->editWebDir = $domain->web_dir;
        $s = $domain->php_settings ?? [];
        $this->memoryMb = (int) ($s['memory_mb'] ?? 0);
        $this->uploadMb = (int) ($s['upload_mb'] ?? 0);
        $this->maxExecSec = (int) ($s['max_execution_sec'] ?? 0);
        $this->maxChildren = (int) ($s['max_children'] ?? 0);
        $this->reset('editPreview', 'editError');
        $this->resetErrorBag();
        Flux::modal('edit-domain')->show();
    }

    public function updatedEditPhp(): void
    {
        $this->editPreview = null;
    }

    public function updatedEditWebDir(): void
    {
        $this->editWebDir = trim(Str::lower($this->editWebDir), " /");
        $this->editPreview = null;
    }

    public function previewUpdate(): void
    {
        $this->authorizeAdmin();
        $domain = Domain::findOrFail($this->editingId);
        $this->updatedEditWebDir();
        $this->validateEdit();

        $this->reset('editPreview', 'editError');
        try {
            $this->editPreview = app(AgentClient::class)->updateDomain($domain->domain, $this->editPhp ?: null, $this->editWebDir, dryRun: true, phpSettings: $this->editedSettings());
        } catch (AgentException $e) {
            report($e);
            $this->editError = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');
        }
    }

    public function applyUpdate(): void
    {
        $this->authorizeAdmin();
        $domain = Domain::findOrFail($this->editingId);
        abort_unless($domain->status === DomainStatus::Active, 422);
        abort_unless($this->editPreview !== null, 422, __('Preview the change first.'));
        $this->validateEdit();

        if (($this->editPreview['status'] ?? '') === 'unchanged') {
            Flux::modal('edit-domain')->close();

            return;
        }
        $domain->forceFill(['status' => DomainStatus::Updating, 'last_error' => null])->save();
        AuditLogger::record('domain.update_requested', $domain->owner, ['domain' => $domain->domain, 'php' => $this->editPhp ?: null, 'web_dir' => $this->editWebDir, 'php_settings' => $this->editedSettings()]);
        UpdateDomain::dispatch($domain->id, $this->editPhp ?: null, $this->editWebDir, Auth::id(), $this->editedSettings());

        $this->reset('editingId', 'editPhp', 'editWebDir', 'editPreview', 'editError');
        Flux::modal('edit-domain')->close();
        Flux::toast(variant: 'success', text: __('Updating :domain…', ['domain' => $domain->domain]));
    }

    /** The site that serves name as an alias, if any. */
    public static function aliasOwner(string $name, ?int $exceptId = null): ?string
    {
        return Domain::whereNotNull('aliases')->when($exceptId, fn ($q) => $q->whereKeyNot($exceptId))->get(['id', 'domain', 'aliases'])
            ->first(fn ($d) => in_array($name, $d->aliases ?? [], true))?->domain;
    }

    /** @return list<string> the aliases typed, normalized like the agent does */
    private function typedAliases(): array
    {
        $out = [];
        foreach (preg_split('/[\s,;]+/', Str::lower($this->aliasesText), -1, PREG_SPLIT_NO_EMPTY) as $a) {
            $a = rtrim($a, '.');
            $a = Str::startsWith($a, 'www.') ? substr($a, 4) : $a; // www. is served with each alias
            $out[$a] = true;
        }
        $out = array_keys($out);
        sort($out);

        return $out;
    }

    /** @return list<string>|null the aliases, or null after adding an error */
    private function validatedAliases(Domain $domain): ?array
    {
        $this->resetErrorBag('aliasesText');
        $aliases = $this->typedAliases();
        if (count($aliases) > self::MAX_ALIASES) {
            $this->addError('aliasesText', __('At most :n aliases per site.', ['n' => self::MAX_ALIASES]));

            return null;
        }
        foreach ($aliases as $a) {
            $error = match (true) {
                ! preg_match(self::DOMAIN_RE, $a) => __(':name is not a valid domain (lowercase, no IP addresses).', ['name' => $a]),
                $a === $domain->domain => __(':name is the site\'s own name.', ['name' => $a]),
                Domain::where('domain', $a)->exists() => __(':name is a site of its own.', ['name' => $a]),
                (bool) ($owner = self::aliasOwner($a, $domain->id)) => __(':name is already an alias of :site.', ['name' => $a, 'site' => $owner]),
                default => null,
            };
            if ($error) {
                $this->addError('aliasesText', $error);

                return null;
            }
        }

        return $aliases;
    }

    public function editAliases(int $id): void
    {
        $this->authorizeAdmin();
        $domain = Domain::findOrFail($id);
        abort_unless($domain->status === DomainStatus::Active, 422);
        $this->aliasesId = $id;
        $this->aliasesText = implode("\n", $domain->aliases ?? []);
        $this->reset('aliasesPreview', 'aliasesError');
        $this->resetErrorBag();
        Flux::modal('aliases-domain')->show();
    }

    public function updatedAliasesText(): void
    {
        $this->aliasesPreview = null;
    }

    public function previewAliases(): void
    {
        $this->authorizeAdmin();
        $domain = Domain::findOrFail($this->aliasesId);
        $this->reset('aliasesPreview', 'aliasesError');
        if (($aliases = $this->validatedAliases($domain)) === null) {
            return;
        }
        try {
            $this->aliasesPreview = app(AgentClient::class)->setAliases($domain->domain, $aliases, dryRun: true);
        } catch (AgentException $e) {
            report($e);
            $this->aliasesError = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');
        }
    }

    public function applyAliases(): void
    {
        $this->authorizeAdmin();
        $domain = Domain::findOrFail($this->aliasesId);
        abort_unless($domain->status === DomainStatus::Active, 422);
        abort_unless($this->aliasesPreview !== null, 422, __('Preview the change first.'));
        if (($aliases = $this->validatedAliases($domain)) === null) {
            return;
        }
        if (($this->aliasesPreview['status'] ?? '') === 'unchanged') {
            Flux::modal('aliases-domain')->close();

            return;
        }
        $domain->forceFill(['status' => DomainStatus::Updating, 'last_error' => null])->save();
        AuditLogger::record('domain.aliases_requested', $domain->owner, ['domain' => $domain->domain, 'from' => $domain->aliases ?? [], 'to' => $aliases]);
        UpdateAliases::dispatch($domain->id, $aliases, Auth::id());

        $this->reset('aliasesId', 'aliasesText', 'aliasesPreview', 'aliasesError');
        Flux::modal('aliases-domain')->close();
        Flux::toast(variant: 'success', text: __('Updating the aliases of :domain…', ['domain' => $domain->domain]));
    }

    public function editHttps(int $id): void
    {
        $this->authorizeAdmin();
        $domain = Domain::findOrFail($id);
        abort_unless($domain->status === DomainStatus::Active, 422);
        $this->httpsId = $id;
        $this->httpsEnable = true;
        $this->httpsHsts = $domain->hsts;
        $this->httpsWww = true;
        $this->httpsMethod = $domain->cert_method ?: 'http-01';
        $this->httpsWildcard = collect($domain->cert_names ?? [])->contains('*.'.$domain->domain);
        $this->httpsMail = collect($domain->cert_names ?? [])->contains('mail.'.$domain->domain);
        $this->reset('httpsPreview', 'httpsError', 'httpsCert', 'httpsKey');
        Flux::modal('https-domain')->show();
    }

    public function updated($property): void
    {
        if (in_array($property, ['memoryMb', 'uploadMb', 'maxExecSec', 'maxChildren'], true)) {
            $this->editPreview = null;
        }
        if (in_array($property, ['httpsEnable', 'httpsHsts', 'httpsWww', 'httpsMethod', 'httpsWildcard', 'httpsMail', 'httpsCert', 'httpsKey'], true)) {
            $this->httpsPreview = null;
        }
    }

    public function previewHttps(): void
    {
        $this->authorizeAdmin();
        $domain = Domain::findOrFail($this->httpsId);
        $this->reset('httpsPreview', 'httpsError');
        $this->validate([
            'httpsMethod' => ['required', 'in:http-01,dns-01,upload'],
            'httpsCert' => ['exclude_unless:httpsMethod,upload', 'exclude_unless:httpsEnable,true', 'required', 'string', 'max:65536'],
            'httpsKey' => ['exclude_unless:httpsMethod,upload', 'exclude_unless:httpsEnable,true', 'required', 'string', 'max:65536'],
        ]);
        try {
            $this->httpsPreview = $this->callHttps($domain, dryRun: true);
        } catch (AgentException $e) {
            report($e);
            $this->httpsError = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');
        }
    }

    private function callHttps(Domain $domain, bool $dryRun): array
    {
        $upload = $this->httpsEnable && $this->httpsMethod === 'upload';

        return app(AgentClient::class)->setHttps($domain->domain, $this->httpsEnable, $this->httpsHsts, $this->httpsWww, dryRun: $dryRun,
            method: $this->httpsMethod, wildcard: $this->httpsMethod === 'dns-01' && $this->httpsWildcard, mail: $this->httpsMail,
            cert: $upload ? $this->httpsCert : null, key: $upload ? $this->httpsKey : null);
    }

    public function applyHttps(): void
    {
        $this->authorizeAdmin();
        $domain = Domain::findOrFail($this->httpsId);
        abort_unless($domain->status === DomainStatus::Active, 422);
        abort_unless($this->httpsPreview !== null, 422, __('Preview the change first.'));
        if (($this->httpsPreview['status'] ?? '') === 'unchanged') {
            Flux::modal('https-domain')->close();

            return;
        }
        if ($this->httpsEnable && $this->httpsMethod === 'upload') {
            // installed right away (no CA involved): the key never enters the queue
            $this->httpsError = null;
            try {
                $res = $this->callHttps($domain, dryRun: false);
            } catch (AgentException $e) {
                report($e);
                $this->httpsError = $e->isPermanent() || $e->getCode() === 500 ? $e->detail() : __('The host agent is not reachable.');

                return;
            }
            $domain->forceFill(['https' => true, 'hsts' => $this->httpsHsts, 'cert_method' => 'upload', 'cert_error' => null, 'last_error' => null])->save();
            app(CertificateSync::class)->refresh(app(AgentClient::class));
            AuditLogger::record('domain.certificate_uploaded', $domain->owner, ['domain' => $domain->domain, 'hsts' => $this->httpsHsts, 'notes' => $res['notes'] ?? []]);
            $this->reset('httpsId', 'httpsPreview', 'httpsError', 'httpsCert', 'httpsKey');
            Flux::modal('https-domain')->close();
            Flux::toast(variant: 'success', text: __('Certificate installed for :domain.', ['domain' => $domain->domain]));

            return;
        }
        $domain->forceFill(['status' => DomainStatus::Updating, 'last_error' => null])->save();
        AuditLogger::record('domain.https_requested', $domain->owner, ['domain' => $domain->domain, 'enable' => $this->httpsEnable, 'hsts' => $this->httpsHsts,
            'method' => $this->httpsMethod, 'wildcard' => $this->httpsMethod === 'dns-01' && $this->httpsWildcard]);
        ConfigureHttps::dispatch($domain->id, $this->httpsEnable, $this->httpsHsts, $this->httpsWww, Auth::id(),
            $this->httpsMethod, $this->httpsMethod === 'dns-01' && $this->httpsWildcard, $this->httpsMail);
        $this->reset('httpsId', 'httpsPreview', 'httpsError', 'httpsCert', 'httpsKey');
        Flux::modal('https-domain')->close();
        Flux::toast(variant: 'success', text: __('Configuring HTTPS for :domain…', ['domain' => $domain->domain]));
    }

    public function confirmDelete(int $id): void
    {
        $this->authorizeAdmin();
        $domain = Domain::findOrFail($id);
        abort_unless($domain->status === DomainStatus::Active, 422);

        $this->deletingId = $id;
        $this->removeUser = false;
        $this->confirmText = '';
        $this->loadDeletePreview();
        Flux::modal('delete-domain')->show();
    }

    public function updatedRemoveUser(): void
    {
        $this->loadDeletePreview();
    }

    private function loadDeletePreview(): void
    {
        $domain = Domain::findOrFail($this->deletingId);
        try {
            $this->deletePreview = app(AgentClient::class)->deleteDomain($domain->domain, $this->removeUser, dryRun: true);
        } catch (AgentException $e) {
            report($e);
            $this->deletePreview = ['steps' => [], 'notes' => [$e->isPermanent() ? $e->detail() : __('The host agent is not reachable.')]];
        }
    }

    public function delete(): void
    {
        $this->authorizeAdmin();
        $domain = Domain::findOrFail($this->deletingId);
        abort_unless($domain->status === DomainStatus::Active, 422);
        $this->resetErrorBag('confirmText');

        if ($this->confirmText !== $domain->domain) {
            $this->addError('confirmText', __('Type the domain name exactly to confirm.'));

            return;
        }

        $domain->forceFill(['status' => DomainStatus::Deleting])->save();
        AuditLogger::record('domain.delete_requested', $domain->owner, ['domain' => $domain->domain, 'remove_user' => $this->removeUser]);
        DeleteDomain::dispatch($domain->id, $this->removeUser, Auth::id());

        $this->reset('deletingId', 'removeUser', 'confirmText', 'deletePreview');
        Flux::modal('delete-domain')->close();
        Flux::toast(variant: 'success', text: __('Deleting :domain…', ['domain' => $domain->domain]));
    }

    public ?int $keptId = null;

    public string $keptConfirm = '';

    public function confirmDeleteKept(int $id): void
    {
        $this->authorizeAdmin();
        $this->keptId = KeptAccount::findOrFail($id)->id;
        $this->keptConfirm = '';
        $this->resetErrorBag('keptConfirm');
        Flux::modal('delete-kept')->show();
    }

    public function deleteKept(): void
    {
        $this->authorizeAdmin();
        $kept = KeptAccount::findOrFail($this->keptId);
        abort_unless($kept->status === 'kept', 422);
        $this->resetErrorBag('keptConfirm');
        if ($this->keptConfirm !== $kept->system_user) {
            $this->addError('keptConfirm', __('Type the account name exactly to confirm.'));

            return;
        }
        $kept->forceFill(['status' => 'deleting', 'last_error' => null])->save();
        AuditLogger::record('account.delete_requested', $kept->owner, ['system_user' => $kept->system_user]);
        DeleteKeptAccount::dispatch($kept->id, Auth::id());
        $this->reset('keptId', 'keptConfirm');
        Flux::modal('delete-kept')->close();
        Flux::toast(variant: 'success', text: __('Deleting :user…', ['user' => $kept->system_user]));
    }

    private function authorizeAdmin(): void
    {
        abort_unless(Auth::user()?->isAdmin(), 403);
    }

    public function with(): array
    {
        $this->authorizeAdmin();
        $domains = Domain::with('owner')->orderBy('domain')->paginate(20);
        $kept = KeptAccount::with('owner')->orderBy('system_user')->get();

        return [
            'kept' => $kept,
            'keptDeleting' => $this->keptId ? KeptAccount::find($this->keptId) : null,
            'domains' => $domains,
            'owners' => User::orderBy('name')->get(['id', 'name', 'email']),
            'busy' => $domains->getCollection()->contains(fn ($d) => $d->status->isBusy()) || $kept->contains('status', 'deleting'),
            'deleting' => $this->deletingId ? Domain::find($this->deletingId) : null,
            'editing' => $this->editingId ? Domain::find($this->editingId) : null,
            'httpsDomain' => $this->httpsId ? Domain::find($this->httpsId) : null,
            'aliasesDomain' => $this->aliasesId ? Domain::find($this->aliasesId) : null,
            'phpVersions' => $this->phpVersions(),
            'phpInfo' => $this->phpInfo(),
        ];
    }
};
?>

<div class="flex h-full w-full flex-1 flex-col gap-6" @if ($busy) wire:poll.3s @endif>
    <x-page-header icon="server-stack" :title="__('Domains')" />
    <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700">
        <flux:heading size="lg" class="mb-3">{{ __('Add a domain') }}</flux:heading>
        <form wire:submit="previewCreate" class="grid gap-3 md:grid-cols-3 md:items-end">
            <flux:input wire:model.blur="domain" :label="__('Domain')" placeholder="example.com" autocomplete="off" />
            <flux:select wire:model.live="ownerId" :label="__('Owner')" :placeholder="__('Choose an account')">
                @foreach ($owners as $o)
                    <flux:select.option :value="$o->id">{{ $o->name }} ({{ $o->email }})</flux:select.option>
                @endforeach
            </flux:select>
            <flux:input wire:model.blur="systemUser" :label="__('System user')" autocomplete="off" />
            <flux:select wire:model.live="php" :label="__('PHP')">
                <flux:select.option value="">{{ __('None (static files only)') }}</flux:select.option>
                @foreach ($phpVersions as $v)
                    <flux:select.option :value="$v">PHP {{ $v }}</flux:select.option>
                @endforeach
            </flux:select>
            <flux:input wire:model.blur="webDir" :label="__('Web directory (optional)')" :description="__('Inside public_html, e.g. public for Laravel')" placeholder="public" autocomplete="off" />
            <div class="md:col-span-3">
                <flux:switch wire:model.live="defaultPage" align="left" :label="__('Show the default page until something is published')" :description="__('Off: visitors see a blank page.')" />
            </div>
            <flux:button type="submit" variant="primary">{{ __('Preview') }}</flux:button>
        </form>
        @if (! $phpVersions)
            <flux:text class="mt-2 text-amber-600">{{ __('No PHP-FPM versions reported by the agent: only static sites can be created. Install php-fpm on the server and restart the agent.') }}</flux:text>
        @endif

        @if ($previewError)
            <flux:callout class="mt-4" variant="danger" icon="exclamation-triangle" :heading="__('The agent refused this change')">
                <pre class="whitespace-pre-wrap text-xs">{{ $previewError }}</pre>
            </flux:callout>
        @endif

        @if ($preview)
            <div class="mt-4 space-y-3" data-test="create-preview">
                <flux:text>{{ __('The agent will:') }}</flux:text>
                <ol class="list-decimal space-y-1 ps-6 text-sm">
                    @foreach ($preview['steps'] as $step)
                        <li>{{ $step }}</li>
                    @endforeach
                </ol>
                @foreach ($preview['notes'] ?? [] as $note)
                    <flux:text class="text-amber-600">{{ $note }}</flux:text>
                @endforeach
                <details>
                    <summary class="cursor-pointer text-sm">{{ __('Generated web server config') }}</summary>
                    <pre class="mt-2 max-h-80 overflow-auto rounded bg-zinc-950 p-3 text-xs text-zinc-100">{{ $preview['config'] ?? '' }}</pre>
                </details>
                @if (! empty($preview['pool_config']))
                    <details>
                        <summary class="cursor-pointer text-sm">{{ __('Generated PHP-FPM pool') }}</summary>
                        <pre class="mt-2 max-h-80 overflow-auto rounded bg-zinc-950 p-3 text-xs text-zinc-100">{{ $preview['pool_config'] }}</pre>
                    </details>
                @endif
                <flux:button wire:click="create" variant="primary" icon="check">{{ __('Create :domain', ['domain' => $domain]) }}</flux:button>
            </div>
        @endif
    </div>

    <flux:table :paginate="$domains">
        <flux:table.columns>
            <flux:table.column>{{ __('Domain') }}</flux:table.column>
            <flux:table.column>{{ __('Owner') }}</flux:table.column>
            <flux:table.column>{{ __('System user') }}</flux:table.column>
            <flux:table.column>{{ __('PHP') }}</flux:table.column>
            <flux:table.column>{{ __('HTTPS') }}</flux:table.column>
            <flux:table.column>{{ __('Status') }}</flux:table.column>
            <flux:table.column></flux:table.column>
        </flux:table.columns>
        <flux:table.rows>
            @forelse ($domains as $d)
                <flux:table.row :key="$d->id" data-test="domain-row">
                    <flux:table.cell class="font-medium">
                        {{ $d->domain }}
                        @foreach ($d->aliases ?? [] as $alias)
                            <div class="text-xs font-normal text-zinc-500" data-test="alias">
                                + {{ $alias }}
                                @if ($d->https && ! $d->certCovers($alias))
                                    <span class="text-amber-600" title="{{ __('Not covered by the certificate: over HTTP it redirects to https://:d. Run HTTPS again to extend the certificate.', ['d' => $d->domain]) }}">({{ __('no HTTPS') }})</span>
                                @endif
                            </div>
                        @endforeach
                    </flux:table.cell>
                    <flux:table.cell>{{ $d->owner?->email ?? __('(deleted account)') }}</flux:table.cell>
                    <flux:table.cell>{{ $d->system_user }}</flux:table.cell>
                    <flux:table.cell>
                        {{ $d->php_version ? 'PHP '.$d->php_version : __('static') }}
                        @if ($d->web_dir !== '')
                            <div class="text-xs text-zinc-500">/{{ $d->web_dir }}</div>
                        @endif
                    </flux:table.cell>
                    <flux:table.cell>
                        @include('partials.cert-badge', ['site' => $d])
                    </flux:table.cell>
                    <flux:table.cell>
                        <flux:badge size="sm" :color="$d->status->color()">{{ $d->status->value }}</flux:badge>
                        @if ($d->last_error)
                            <details class="mt-1 max-w-md text-xs text-red-600">
                                <summary class="cursor-pointer">{{ __('Error') }}</summary>
                                <pre class="whitespace-pre-wrap">{{ $d->last_error }}</pre>
                            </details>
                        @endif
                    </flux:table.cell>
                    <flux:table.cell>
                        @if ($d->status === \App\Enums\DomainStatus::Active)
                            <flux:button size="sm" wire:click="editSettings({{ $d->id }})">{{ __('Settings') }}</flux:button>
                            <flux:button size="sm" wire:click="editAliases({{ $d->id }})">{{ __('Aliases') }}</flux:button>
                            <flux:button size="sm" wire:click="editHttps({{ $d->id }})">{{ __('HTTPS') }}</flux:button>
                            <flux:button size="sm" variant="danger" wire:click="confirmDelete({{ $d->id }})">{{ __('Delete') }}</flux:button>
                        @elseif ($d->status === \App\Enums\DomainStatus::Failed)
                            <flux:button size="sm" wire:click="retry({{ $d->id }})">{{ __('Retry') }}</flux:button>
                            <flux:button size="sm" variant="ghost" wire:click="discard({{ $d->id }})" wire:confirm="{{ __('Remove this failed entry from the panel?') }}">{{ __('Discard') }}</flux:button>
                        @endif
                    </flux:table.cell>
                </flux:table.row>
            @empty
                <flux:table.row>
                    <flux:table.cell colspan="7" class="text-center text-zinc-500">{{ __('No domains yet.') }}</flux:table.cell>
                </flux:table.row>
            @endforelse
        </flux:table.rows>
    </flux:table>

    @if ($kept->isNotEmpty())
        <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700" data-test="kept-accounts">
            <flux:heading size="lg">{{ __('System accounts without sites') }}</flux:heading>
            <flux:text class="mb-3">{{ __('Their last site was deleted, but the account and its files were kept. They still belong to their owner, who cannot be deleted until they are gone. Create a site for the same owner with this system user to use one again.') }}</flux:text>
            <flux:table>
                <flux:table.columns>
                    <flux:table.column>{{ __('System user') }}</flux:table.column>
                    <flux:table.column>{{ __('Owner') }}</flux:table.column>
                    <flux:table.column>{{ __('Kept since') }}</flux:table.column>
                    <flux:table.column></flux:table.column>
                </flux:table.columns>
                <flux:table.rows>
                    @foreach ($kept as $k)
                        <flux:table.row :key="'kept-'.$k->id">
                            <flux:table.cell class="font-mono">{{ $k->system_user }}</flux:table.cell>
                            <flux:table.cell>{{ $k->owner?->name }}</flux:table.cell>
                            <flux:table.cell>{{ $k->created_at->toDateString() }}</flux:table.cell>
                            <flux:table.cell class="text-right">
                                @if ($k->status === 'deleting')
                                    <flux:badge color="amber">{{ __('deleting') }}</flux:badge>
                                @else
                                    @if ($k->last_error)
                                        <flux:text size="sm" class="mb-1 text-red-600">{{ $k->last_error }}</flux:text>
                                    @endif
                                    <flux:button size="sm" variant="danger" wire:click="confirmDeleteKept({{ $k->id }})">{{ __('Delete with its files') }}</flux:button>
                                @endif
                            </flux:table.cell>
                        </flux:table.row>
                    @endforeach
                </flux:table.rows>
            </flux:table>
        </div>
    @endif

    <flux:modal name="delete-kept" class="max-w-xl">
        @if ($keptDeleting)
            <form wire:submit="deleteKept" class="space-y-4">
                <flux:heading size="lg">{{ __('Delete system user :user?', ['user' => $keptDeleting->system_user]) }}</flux:heading>
                <flux:callout variant="danger" icon="exclamation-triangle">{{ __('The account, its home directory with all files, its cron jobs and SFTP keys are deleted. This cannot be undone.') }}</flux:callout>
                <flux:input wire:model="keptConfirm" :label="__('Type :user to confirm', ['user' => $keptDeleting->system_user])" autocomplete="off" />
                <div class="flex justify-end gap-2">
                    <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                    <flux:button type="submit" variant="danger">{{ __('Delete') }}</flux:button>
                </div>
            </form>
        @endif
    </flux:modal>

    <flux:modal name="edit-domain" class="max-w-2xl">
        @if ($editing)
            <form wire:submit="previewUpdate" class="space-y-4">
                <flux:heading size="lg">{{ __(':domain settings', ['domain' => $editing->domain]) }}</flux:heading>
                <flux:select wire:model.live="editPhp" :label="__('PHP')">
                    <flux:select.option value="">{{ __('None (static files only)') }}</flux:select.option>
                    @foreach ($phpVersions as $v)
                        <flux:select.option :value="$v">PHP {{ $v }}</flux:select.option>
                    @endforeach
                </flux:select>
                <flux:input wire:model.blur="editWebDir" :label="__('Web directory')" :description="__('Inside public_html. Created if missing; existing files are not moved.')" placeholder="public" autocomplete="off" />
                @if ($editPhp !== '')
                    @php($def = $phpInfo['defaults'] ?? [])
                    <div class="grid grid-cols-2 gap-3" data-test="php-limits">
                        <flux:input type="number" wire:model.live.debounce.500ms="memoryMb" :label="__('Memory limit (MB)')" :description="__('0 = default (:n)', ['n' => $def['memory_mb'] ?? 256])" min="0" />
                        <flux:input type="number" wire:model.live.debounce.500ms="uploadMb" :label="__('Max upload (MB)')" :description="__('0 = default (:n). Request size limit follows.', ['n' => $def['upload_mb'] ?? 64])" min="0" />
                        <flux:input type="number" wire:model.live.debounce.500ms="maxExecSec" :label="__('Max execution time (s)')" :description="__('0 = default (:n). Timeouts follow.', ['n' => $def['max_execution_sec'] ?? 60])" min="0" />
                        <flux:input type="number" wire:model.live.debounce.500ms="maxChildren" :label="__('Max PHP workers')" :description="__('0 = server default (:n)', ['n' => $phpInfo['default_max_children'] ?? 5])" min="0" />
                    </div>
                    @if ($ext = ($phpInfo['extensions'][$editPhp] ?? []))
                        <details class="text-sm">
                            <summary class="cursor-pointer text-zinc-500">{{ __('PHP :v extensions (:n loaded)', ['v' => $editPhp, 'n' => count($ext)]) }}</summary>
                            <p class="mt-1 font-mono text-xs" data-test="php-extensions">{{ implode(', ', $ext) }}</p>
                            <flux:text size="sm">{{ __('Others are installed by an administrator with the system package manager (e.g. php:v-intl).', ['v' => $editPhp]) }}</flux:text>
                        </details>
                    @endif
                @endif
                @if ($editError)
                    <flux:callout variant="danger" icon="exclamation-triangle" :heading="__('The agent refused this change')">
                        <pre class="whitespace-pre-wrap text-xs">{{ $editError }}</pre>
                    </flux:callout>
                @endif
                @if ($editPreview)
                    <div class="space-y-2" data-test="update-preview">
                        @if (($editPreview['status'] ?? '') === 'unchanged')
                            <flux:text>{{ __('Nothing to change.') }}</flux:text>
                        @else
                            <flux:text>{{ __('The agent will:') }}</flux:text>
                            <ol class="list-decimal space-y-1 ps-6 text-sm">
                                @foreach ($editPreview['steps'] ?? [] as $step)
                                    <li>{{ $step }}</li>
                                @endforeach
                            </ol>
                        @endif
                        @foreach ($editPreview['notes'] ?? [] as $note)
                            <flux:text class="text-amber-600">{{ $note }}</flux:text>
                        @endforeach
                    </div>
                @endif
                <div class="flex justify-end gap-2">
                    <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                    <flux:button type="submit">{{ __('Preview') }}</flux:button>
                    @if ($editPreview)
                        <flux:button wire:click="applyUpdate" variant="primary">{{ __('Apply') }}</flux:button>
                    @endif
                </div>
            </form>
        @endif
    </flux:modal>

    <flux:modal name="https-domain" class="max-w-2xl">
        @if ($httpsDomain)
            <form wire:submit="previewHttps" class="space-y-4">
                <flux:heading size="lg">{{ __('HTTPS for :domain', ['domain' => $httpsDomain->domain]) }}</flux:heading>
                <flux:switch wire:model.live="httpsEnable" :label="__('HTTPS enabled (HTTP redirects to HTTPS)')" />
                @if ($httpsEnable)
                    <flux:radio.group wire:model.live="httpsMethod" :label="__('Certificate')">
                        <flux:radio value="http-01" :label="__('Let\'s Encrypt, checked over HTTP')" :description="__('Free, renewed automatically. The domain must already point at this server and port 80 must be reachable.')" />
                        <flux:radio value="dns-01" :label="__('Let\'s Encrypt, checked over DNS')" :description="__('Free, renewed automatically, wildcards possible, no open port 80 needed. The domain\'s DNS must be hosted on this server, reach it through a CNAME from _acme-challenge, or be at a DNS provider whose account is added under Mail & DNS settings.')" />
                        <flux:radio value="upload" :label="__('Upload a certificate')" :description="__('From another CA (e.g. an EV or organization certificate). Not renewed by this server: you will be warned 30 days before it expires.')" />
                    </flux:radio.group>
                    @if ($httpsMethod === 'dns-01')
                        <flux:checkbox wire:model.live="httpsWildcard" :label="__('Wildcard: cover every name under :domain (*.:domain)', ['domain' => $httpsDomain->domain])" />
                    @endif
                    @if ($httpsMethod === 'upload')
                        <flux:textarea wire:model.blur="httpsCert" rows="5" class="font-mono text-xs" :label="__('Certificate (PEM), followed by its intermediate certificates')" placeholder="-----BEGIN CERTIFICATE-----" />
                        <flux:textarea wire:model.blur="httpsKey" rows="4" class="font-mono text-xs" :label="__('Private key (PEM, without passphrase)')" placeholder="-----BEGIN PRIVATE KEY-----" />
                    @endif
                    @if (! ($httpsMethod === 'dns-01' && $httpsWildcard))
                        <flux:checkbox wire:model.live="httpsWww" :label="$httpsMethod === 'upload' ? __('The certificate should cover www.:domain', ['domain' => $httpsDomain->domain]) : __('Also cover www.:domain (if it resolves)', ['domain' => $httpsDomain->domain])" />
                        <flux:checkbox wire:model.live="httpsMail" :label="__('Also cover mail.:domain, so mail programs can use it as their server name', ['domain' => $httpsDomain->domain])" />
                    @endif
                    <flux:checkbox wire:model.live="httpsHsts" :label="__('HSTS: tell browsers to use HTTPS only, for two years')"
                        :description="__('Hard to undo: browsers will refuse plain HTTP for this domain until it expires. Enable once HTTPS works.')" />
                @endif
                @if ($httpsError)
                    <flux:callout variant="danger" icon="exclamation-triangle" :heading="__('The agent refused this change')">
                        <pre class="whitespace-pre-wrap text-xs">{{ $httpsError }}</pre>
                    </flux:callout>
                @endif
                @if ($httpsPreview)
                    <div class="space-y-2" data-test="https-preview">
                        @if (($httpsPreview['status'] ?? '') === 'unchanged')
                            <flux:text>{{ __('Nothing to change.') }}</flux:text>
                        @else
                            <ol class="list-decimal space-y-1 ps-6 text-sm">
                                @foreach ($httpsPreview['steps'] ?? [] as $step)
                                    <li>{{ $step }}</li>
                                @endforeach
                            </ol>
                        @endif
                        @foreach ($httpsPreview['notes'] ?? [] as $note)
                            <flux:text class="text-amber-600">{{ $note }}</flux:text>
                        @endforeach
                    </div>
                @endif
                <div class="flex justify-end gap-2">
                    <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                    <flux:button type="submit">{{ __('Preview') }}</flux:button>
                    @if ($httpsPreview)
                        <flux:button wire:click="applyHttps" variant="primary">{{ __('Apply') }}</flux:button>
                    @endif
                </div>
            </form>
        @endif
    </flux:modal>

    <flux:modal name="aliases-domain" class="max-w-2xl">
        @if ($aliasesDomain)
            <form wire:submit="previewAliases" class="space-y-4">
                <flux:heading size="lg">{{ __('Aliases of :domain', ['domain' => $aliasesDomain->domain]) }}</flux:heading>
                <flux:text>{{ __('Other domains that show this site, one per line (www. is served with each). Point them at this server in DNS. With HTTPS, the certificate is extended to the aliases that already point here; the others redirect to https://:domain until it covers them.', ['domain' => $aliasesDomain->domain]) }}</flux:text>
                <flux:textarea wire:model.live.debounce.500ms="aliasesText" rows="5" :label="__('Aliases')" placeholder="example.net&#10;example-shop.org" />
                @if ($aliasesError)
                    <flux:callout variant="danger" icon="exclamation-triangle" :heading="__('The agent refused this change')">
                        <pre class="whitespace-pre-wrap text-xs">{{ $aliasesError }}</pre>
                    </flux:callout>
                @endif
                @if ($aliasesPreview)
                    <div class="space-y-2" data-test="aliases-preview">
                        @if (($aliasesPreview['status'] ?? '') === 'unchanged')
                            <flux:text>{{ __('Nothing to change.') }}</flux:text>
                        @else
                            <ol class="list-decimal space-y-1 ps-6 text-sm">
                                @foreach ($aliasesPreview['steps'] ?? [] as $step)
                                    <li>{{ $step }}</li>
                                @endforeach
                            </ol>
                        @endif
                        @foreach ($aliasesPreview['notes'] ?? [] as $note)
                            <flux:text class="text-amber-600">{{ $note }}</flux:text>
                        @endforeach
                        @if (! empty($aliasesPreview['config']))
                            <details>
                                <summary class="cursor-pointer text-sm">{{ __('Generated web server config') }}</summary>
                                <pre class="mt-2 max-h-80 overflow-auto rounded bg-zinc-950 p-3 text-xs text-zinc-100">{{ $aliasesPreview['config'] }}</pre>
                            </details>
                        @endif
                    </div>
                @endif
                <div class="flex justify-end gap-2">
                    <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                    <flux:button type="submit">{{ __('Preview') }}</flux:button>
                    @if ($aliasesPreview)
                        <flux:button wire:click="applyAliases" variant="primary">{{ __('Apply') }}</flux:button>
                    @endif
                </div>
            </form>
        @endif
    </flux:modal>

    <flux:modal name="delete-domain" class="max-w-xl">
        @if ($deleting)
            <form wire:submit="delete" class="space-y-4">
                <flux:heading size="lg">{{ __('Delete :domain?', ['domain' => $deleting->domain]) }}</flux:heading>
                <flux:checkbox wire:model.live="removeUser" :label="__('Also delete system user :user and ALL its files (irreversible)', ['user' => $deleting->system_user])" />
                @if ($deletePreview)
                    <ol class="list-decimal space-y-1 ps-6 text-sm" data-test="delete-preview">
                        @foreach ($deletePreview['steps'] ?? [] as $step)
                            <li @class(['font-semibold text-red-600' => str_contains($step, 'irreversible')])>{{ $step }}</li>
                        @endforeach
                    </ol>
                    @foreach ($deletePreview['notes'] ?? [] as $note)
                        <flux:text class="text-amber-600">{{ $note }}</flux:text>
                    @endforeach
                @endif
                <flux:input wire:model="confirmText" :label="__('Type :domain to confirm', ['domain' => $deleting->domain])" autocomplete="off" />
                <div class="flex justify-end gap-2">
                    <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                    <flux:button type="submit" variant="danger">{{ __('Delete') }}</flux:button>
                </div>
            </form>
        @endif
    </flux:modal>
</div>
