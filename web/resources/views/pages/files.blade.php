<?php

use App\Audit\AuditLogger;
use App\Jobs\RunFileOperation;
use App\Models\Domain;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use App\Support\HostingAccounts;
use Flux\Flux;
use Illuminate\Support\Facades\Auth;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Str;
use Livewire\Attributes\Title;
use Livewire\Attributes\Url;
use Livewire\Component;
use Livewire\WithFileUploads;

/**
 * Web file manager: a hosting account's home exactly as SFTP shows it
 * ("/" is the home). Every operation runs on the server as the account.
 */
new #[Title('Files')] class extends Component {
    use WithFileUploads;

    #[Url]
    public string $account = '';

    #[Url]
    public string $path = '/';

    /** @var list<string> paths of the ticked entries */
    public array $selected = [];

    // editor
    public ?string $editPath = null;
    public string $content = '';
    public int $editMtime = 0;

    // the one-field dialogs: rename, copy, chmod, mkdir, newfile, compress, extract
    public ?string $action = null;
    public ?string $target = null; // the entry acted on
    public string $value = '';
    public bool $overwrite = false;

    public array $uploads = [];
    public bool $uploadOverwrite = false;

    /** token of a queued long operation, polled */
    public ?string $pending = null;
    public ?string $pendingLabel = null;

    public ?string $error = null;

    public function mount(): void
    {
        $accounts = HostingAccounts::for(Auth::user());
        if (! in_array($this->account, $accounts, true)) {
            $this->account = $accounts[0] ?? '';
        }
        $this->path = $this->normalize($this->path);
    }

    private function authorizeAccount(): void
    {
        abort_unless(HostingAccounts::allows(Auth::user(), $this->account), 403);
    }

    private function normalize(string $p): string
    {
        $parts = [];
        foreach (explode('/', str_replace("\0", '', $p)) as $seg) {
            if ($seg === '' || $seg === '.') {
                continue;
            }
            if ($seg === '..') {
                array_pop($parts);
            } else {
                $parts[] = $seg;
            }
        }

        return '/'.implode('/', $parts);
    }

    private function child(string $name): string
    {
        abort_if($name === '' || str_contains($name, '/') || $name === '.' || $name === '..' || str_contains($name, "\0"), 422);

        return rtrim($this->path, '/').'/'.$name;
    }

    private function fail(AgentException $e): void
    {
        if (! $e->isPermanent()) {
            report($e);
        }
        $this->error = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');
    }

    private function audit(string $op, array $meta): void
    {
        AuditLogger::record('files.'.$op, Domain::where('system_user', $this->account)->first()?->owner, ['user' => $this->account] + $meta);
    }

    public function updatedAccount(): void
    {
        $this->authorizeAccount();
        $this->path = '/';
        $this->reset('selected', 'error');
    }

    public function open(string $path): void
    {
        $this->authorizeAccount();
        $this->path = $this->normalize($path);
        $this->reset('selected', 'error');
    }

    public function edit(string $path): void
    {
        $this->authorizeAccount();
        $this->error = null;
        try {
            $file = app(AgentClient::class)->readFile($this->account, $path, config('mycpanel.files.max_edit_bytes'));
        } catch (AgentException $e) {
            $this->fail($e);

            return;
        }
        if (str_contains(substr($file['content'], 0, 8192), "\0") || ! mb_check_encoding($file['content'], 'UTF-8')) {
            $this->error = __(':p is not a text file; download it instead.', ['p' => $path]);

            return;
        }
        $this->editPath = $path;
        $this->content = $file['content'];
        $this->editMtime = $file['mtime'];
        Flux::modal('file-edit')->show();
    }

    public function save(): void
    {
        $this->authorizeAccount();
        abort_unless($this->editPath !== null, 422);
        $this->validate(['content' => ['string', 'max:'.config('mycpanel.files.max_edit_bytes')]]);
        $this->error = null;
        try {
            $res = app(AgentClient::class)->writeFile($this->account, $this->editPath, $this->content, overwrite: true, expectMtime: $this->editMtime);
        } catch (AgentException $e) {
            $this->fail($e);

            return;
        }
        $this->editMtime = (int) ($res['entry']['mtime'] ?? 0);
        $this->audit('edited', ['path' => $this->editPath, 'size' => strlen($this->content)]);
        Flux::toast(variant: 'success', text: __('Saved :p', ['p' => $this->editPath]));
    }

    public function closeEditor(): void
    {
        $this->reset('editPath', 'content', 'editMtime');
        Flux::modal('file-edit')->close();
    }

    /** Opens a one-field dialog; $target is the entry's path (or null). */
    public function ask(string $action, ?string $target = null): void
    {
        $this->authorizeAccount();
        abort_unless(in_array($action, ['rename', 'copy', 'chmod', 'mkdir', 'newfile', 'compress', 'extract'], true), 422);
        $this->reset('error', 'overwrite');
        $this->resetErrorBag();
        $this->action = $action;
        $this->target = $target;
        $base = $target !== null ? basename($target) : '';
        $this->value = match ($action) {
            'rename' => $target ?? '',
            'copy' => $target !== null ? $this->path === '/' ? '/copy of '.$base : rtrim($this->path, '/').'/copy of '.$base : '',
            'chmod' => (string) ($this->modeOf($target) ?? '0644'),
            'compress' => ($this->selected ? (count($this->selected) === 1 ? basename($this->selected[0]) : 'archive') : 'archive').'.zip',
            'extract' => $this->path,
            default => '',
        };
        Flux::modal('file-action')->show();
    }

    private function modeOf(?string $target): ?string
    {
        if ($target === null) {
            return null;
        }
        try {
            return app(AgentClient::class)->statFile($this->account, $target)['mode'] ?? null;
        } catch (AgentException) {
            return null;
        }
    }

    public function perform(): void
    {
        $this->authorizeAccount();
        $this->error = null;
        $this->resetErrorBag();
        $client = app(AgentClient::class);
        $v = trim($this->value);
        try {
            switch ($this->action) {
                case 'mkdir':
                    $client->fileOp($this->account, 'mkdir', ['path' => $this->child($v)]);
                    $this->audit('mkdir', ['path' => $this->child($v)]);
                    break;
                case 'newfile':
                    $client->writeFile($this->account, $this->child($v), '');
                    $this->audit('created', ['path' => $this->child($v)]);
                    break;
                case 'rename':
                    abort_unless($this->target !== null, 422);
                    $to = $this->normalize(str_starts_with($v, '/') ? $v : rtrim($this->path, '/').'/'.$v);
                    $client->fileOp($this->account, 'rename', ['path' => $this->target, 'to' => $to, 'overwrite' => $this->overwrite]);
                    $this->audit('rename', ['path' => $this->target, 'to' => $to]);
                    break;
                case 'chmod':
                    abort_unless($this->target !== null, 422);
                    if (! preg_match('/^0?[0-7]{3}$/', $v)) {
                        $this->addError('value', __('Use three octal digits, such as 644 or 755.'));

                        return;
                    }
                    $client->fileOp($this->account, 'chmod', ['path' => $this->target, 'mode' => octdec($v)]);
                    $this->audit('chmod', ['path' => $this->target, 'mode' => $v]);
                    break;
                case 'copy':
                    abort_unless($this->target !== null, 422);
                    $to = $this->normalize(str_starts_with($v, '/') ? $v : rtrim($this->path, '/').'/'.$v);
                    $this->queue('copy', ['path' => $this->target, 'to' => $to], __('Copying :p', ['p' => basename($this->target)]));
                    break;
                case 'compress':
                    abort_unless($this->selected, 422);
                    $this->queue('compress', ['paths' => array_values($this->selected), 'to' => $this->child($v)], __('Compressing into :n', ['n' => $v]));
                    break;
                case 'extract':
                    abort_unless($this->target !== null, 422);
                    $this->queue('extract', ['path' => $this->target, 'to' => $this->normalize($v), 'overwrite' => $this->overwrite], __('Extracting :p', ['p' => basename($this->target)]));
                    break;
                default:
                    abort(422);
            }
        } catch (AgentException $e) {
            $this->fail($e);

            return;
        }
        Flux::modal('file-action')->close();
        $this->reset('action', 'target', 'value', 'overwrite');
    }

    public function deleteSelected(): void
    {
        $this->authorizeAccount();
        abort_unless($this->selected, 422);
        $this->queue('delete', ['paths' => array_values($this->selected)], trans_choice('Deleting :n item|Deleting :n items', count($this->selected), ['n' => count($this->selected)]));
        Flux::modal('file-delete')->close();
    }

    private function queue(string $op, array $params, string $label): void
    {
        $this->pending = (string) Str::uuid();
        $this->pendingLabel = $label;
        Cache::put(RunFileOperation::key($this->pending), ['status' => 'queued'], 3600);
        RunFileOperation::dispatch(Auth::id(), $this->account, $op, $params, $this->pending);
        $this->checkPending();
    }

    public function checkPending(): void
    {
        if ($this->pending === null) {
            return;
        }
        $state = Cache::get(RunFileOperation::key($this->pending));
        if (! is_array($state) || in_array($state['status'] ?? '', ['queued', 'running'], true)) {
            return;
        }
        if ($state['status'] === 'done') {
            $skipped = $state['result']['skipped'] ?? [];
            Flux::toast(variant: $skipped ? 'warning' : 'success', text: $this->pendingLabel.': '.__('done').($skipped ? ' — '.__('skipped: :s', ['s' => implode(', ', array_slice($skipped, 0, 5))]) : ''));
            $this->selected = [];
        } else {
            $this->error = $state['error'] ?? __('The operation failed.');
        }
        Cache::forget(RunFileOperation::key($this->pending));
        $this->reset('pending', 'pendingLabel');
    }

    // not upload(): $wire.upload is Livewire's own file-upload helper in the browser
    public function uploadFiles(): void
    {
        $this->authorizeAccount();
        $this->validate(['uploads' => ['required', 'array', 'max:50'], 'uploads.*' => ['file', 'max:'.\App\Support\UploadLimit::fileKb()]]);
        $this->error = null;
        $client = app(AgentClient::class);
        $done = 0;
        foreach ($this->uploads as $file) {
            $name = basename(str_replace('\\', '/', $file->getClientOriginalName()));
            if ($name === '' || $name === '.' || $name === '..') {
                continue;
            }
            // the HTTP client owns (and closes) the stream
            $stream = fopen($file->getRealPath(), 'rb');
            try {
                $client->writeFile($this->account, $this->child($name), $stream, overwrite: $this->uploadOverwrite);
                $done++;
                $this->audit('uploaded', ['path' => $this->child($name), 'size' => $file->getSize()]);
            } catch (AgentException $e) {
                $this->fail($e);
                break;
            } finally {
                $file->delete();
            }
        }
        $this->reset('uploads');
        if ($done) {
            Flux::toast(variant: 'success', text: trans_choice(':n file uploaded|:n files uploaded', $done, ['n' => $done]));
        }
        if (! $this->error) {
            Flux::modal('file-upload')->close();
        }
    }

    public function with(): array
    {
        $listing = null;
        $agentError = null;
        if ($this->account !== '') {
            $this->authorizeAccount();
            try {
                $listing = app(AgentClient::class)->listFiles($this->account, $this->path);
            } catch (AgentException $e) {
                if ($e->getCode() === 503) {
                    $agentError = __('The file manager is not enabled on the agent (start it with --files).');
                } elseif ($e->isPermanent()) {
                    $agentError = $e->detail();
                } else {
                    report($e);
                    $agentError = __('The host agent is not reachable.');
                }
            }
        }
        $crumbs = [];
        $acc = '';
        foreach (array_filter(explode('/', $this->path), 'strlen') as $seg) {
            $acc .= '/'.$seg;
            $crumbs[] = ['name' => $seg, 'path' => $acc];
        }

        return [
            'accounts' => HostingAccounts::for(Auth::user()),
            'listing' => $listing,
            'agentError' => $agentError,
            'crumbs' => $crumbs,
            'maxEdit' => config('mycpanel.files.max_edit_bytes'),
            'maxUploadMb' => \App\Support\UploadLimit::fileMb(),
        ];
    }
};
?>

<div class="flex h-full w-full flex-1 flex-col gap-4" @if ($pending) wire:poll.2s="checkPending" @endif>
    <div class="flex flex-wrap items-center justify-between gap-2">
        <x-page-header icon="folder-open" :title="__('Files')" />
        @if (count($accounts) > 1)
            <flux:select wire:model.live="account" class="max-w-xs" data-test="account">
                @foreach ($accounts as $a)
                    <flux:select.option :value="$a">{{ $a }}</flux:select.option>
                @endforeach
            </flux:select>
        @endif
    </div>

    @if ($account === '')
        <flux:text>{{ __('You have no sites yet. An administrator can create one for you.') }}</flux:text>
    @else
        <flux:text size="sm">{{ __('The home folder of :a, as SFTP shows it. Changes are made as :a, with its permissions.', ['a' => $account]) }}</flux:text>

        <div class="flex flex-wrap items-center gap-1 font-mono text-sm" data-test="crumbs">
            <flux:button size="xs" variant="ghost" wire:click="open('/')">~{{ $account }}</flux:button>
            @foreach ($crumbs as $c)
                <span class="text-zinc-400">/</span>
                <flux:button size="xs" variant="ghost" wire:click="open(@js($c['path']))">{{ $c['name'] }}</flux:button>
            @endforeach
        </div>

        <div class="flex flex-wrap gap-2">
            <flux:button size="sm" icon="folder-plus" wire:click="ask('mkdir')">{{ __('New folder') }}</flux:button>
            <flux:button size="sm" icon="document-plus" wire:click="ask('newfile')">{{ __('New file') }}</flux:button>
            <flux:modal.trigger name="file-upload"><flux:button size="sm" icon="arrow-up-tray">{{ __('Upload') }}</flux:button></flux:modal.trigger>
            @if ($selected)
                <flux:button size="sm" icon="archive-box" wire:click="ask('compress')">{{ __('Compress (:n)', ['n' => count($selected)]) }}</flux:button>
                <flux:modal.trigger name="file-delete"><flux:button size="sm" icon="trash" variant="danger">{{ __('Delete (:n)', ['n' => count($selected)]) }}</flux:button></flux:modal.trigger>
            @endif
        </div>

        @if ($pending)
            <flux:callout icon="arrow-path" data-test="pending">{{ $pendingLabel }}…</flux:callout>
        @endif
        @if ($error)
            <flux:callout variant="danger" icon="exclamation-triangle" data-test="error">{{ $error }}</flux:callout>
        @endif
        @if ($agentError)
            <flux:callout variant="warning" icon="exclamation-triangle">{{ $agentError }}</flux:callout>
        @endif

        @if ($listing)
            <flux:table>
                <flux:table.columns>
                    <flux:table.column class="w-8"></flux:table.column>
                    <flux:table.column>{{ __('Name') }}</flux:table.column>
                    <flux:table.column>{{ __('Size') }}</flux:table.column>
                    <flux:table.column>{{ __('Modified') }}</flux:table.column>
                    <flux:table.column>{{ __('Mode') }}</flux:table.column>
                    <flux:table.column></flux:table.column>
                </flux:table.columns>
                <flux:table.rows>
                    @if ($path !== '/')
                        <flux:table.row>
                            <flux:table.cell></flux:table.cell>
                            <flux:table.cell colspan="5"><flux:button size="xs" variant="ghost" icon="arrow-uturn-up" wire:click="open(@js(dirname($path)))">..</flux:button></flux:table.cell>
                        </flux:table.row>
                    @endif
                    @forelse ($listing['entries'] as $e)
                        @php($isDir = $e['type'] === 'dir' || ($e['link_type'] ?? '') === 'dir')
                        <flux:table.row :key="$e['path']" data-test="entry">
                            <flux:table.cell><flux:checkbox wire:model.live="selected" :value="$e['path']" /></flux:table.cell>
                            <flux:table.cell class="font-mono text-sm">
                                @if ($isDir)
                                    <button type="button" class="inline-flex items-center gap-1 hover:underline" wire:click="open(@js($e['path']))"><flux:icon.folder variant="mini" class="text-amber-500" />{{ $e['name'] }}</button>
                                @elseif ($e['type'] === 'file' || ($e['link_type'] ?? '') === 'file')
                                    <span class="inline-flex items-center gap-1"><flux:icon.document variant="mini" class="text-zinc-400" />{{ $e['name'] }}</span>
                                @else
                                    <span class="inline-flex items-center gap-1 text-zinc-500"><flux:icon.question-mark-circle variant="mini" />{{ $e['name'] }}</span>
                                @endif
                                @if ($e['type'] === 'link')
                                    <span class="text-xs text-zinc-500">→ {{ $e['link'] }}{{ ($e['link_type'] ?? '') === 'broken' ? ' ('.__('broken').')' : '' }}</span>
                                @endif
                            </flux:table.cell>
                            <flux:table.cell class="text-sm">{{ $e['type'] === 'file' ? \Illuminate\Support\Number::fileSize($e['size']) : '' }}</flux:table.cell>
                            <flux:table.cell class="text-sm">{{ \Illuminate\Support\Carbon::createFromTimestamp(intdiv($e['mtime'], 1000000000))->diffForHumans() }}</flux:table.cell>
                            <flux:table.cell class="font-mono text-sm">{{ $e['type'] === 'link' ? '' : $e['mode'] }}</flux:table.cell>
                            <flux:table.cell>
                                <flux:dropdown>
                                    <flux:button size="xs" icon="ellipsis-horizontal" variant="ghost" />
                                    <flux:menu>
                                        @if ($e['type'] === 'file')
                                            @if ($e['size'] <= $maxEdit)
                                                <flux:menu.item icon="pencil-square" wire:click="edit(@js($e['path']))">{{ __('Edit') }}</flux:menu.item>
                                            @endif
                                            <flux:menu.item icon="arrow-down-tray" :href="route('files.download', ['account' => $account, 'path' => $e['path']])">{{ __('Download') }}</flux:menu.item>
                                            @if (\App\Support\FileTypes::isArchive($e['name']))
                                                <flux:menu.item icon="archive-box-arrow-down" wire:click="ask('extract', @js($e['path']))">{{ __('Extract') }}</flux:menu.item>
                                            @endif
                                        @endif
                                        <flux:menu.item icon="pencil" wire:click="ask('rename', @js($e['path']))">{{ __('Rename / move') }}</flux:menu.item>
                                        <flux:menu.item icon="document-duplicate" wire:click="ask('copy', @js($e['path']))">{{ __('Copy') }}</flux:menu.item>
                                        @if ($e['type'] !== 'link')
                                            <flux:menu.item icon="lock-closed" wire:click="ask('chmod', @js($e['path']))">{{ __('Permissions') }}</flux:menu.item>
                                        @endif
                                    </flux:menu>
                                </flux:dropdown>
                            </flux:table.cell>
                        </flux:table.row>
                    @empty
                        <flux:table.row><flux:table.cell colspan="6" class="text-zinc-500">{{ __('This folder is empty.') }}</flux:table.cell></flux:table.row>
                    @endforelse
                </flux:table.rows>
            </flux:table>
            @if ($listing['truncated'] ?? false)
                <flux:text size="sm" class="text-amber-600">{{ __('Only the first 5000 entries are shown; use SFTP for folders this large.') }}</flux:text>
            @endif
        @endif
    @endif

    <flux:modal name="file-edit" class="w-full max-w-5xl" :dismissible="false">
        <div class="space-y-3">
            <flux:heading size="lg" class="font-mono">{{ $editPath }}</flux:heading>
            @if ($error)
                <flux:callout variant="danger" icon="exclamation-triangle">{{ $error }}</flux:callout>
            @endif
            <textarea wire:model="content" spellcheck="false" class="h-[60vh] w-full rounded-lg border border-zinc-300 bg-white p-3 font-mono text-sm dark:border-zinc-600 dark:bg-zinc-900" data-test="editor"></textarea>
            <div class="flex justify-end gap-2">
                <flux:button variant="ghost" wire:click="closeEditor">{{ __('Close') }}</flux:button>
                <flux:button variant="primary" wire:click="save">{{ __('Save') }}</flux:button>
            </div>
        </div>
    </flux:modal>

    <flux:modal name="file-action" class="max-w-lg">
        <form wire:submit="perform" class="space-y-4">
            <flux:heading size="lg">
                {{ match ($action) {
                    'mkdir' => __('New folder'),
                    'newfile' => __('New file'),
                    'rename' => __('Rename or move :n', ['n' => basename((string) $target)]),
                    'copy' => __('Copy :n', ['n' => basename((string) $target)]),
                    'chmod' => __('Permissions of :n', ['n' => basename((string) $target)]),
                    'compress' => __('Compress :n item(s)', ['n' => count($selected)]),
                    'extract' => __('Extract :n', ['n' => basename((string) $target)]),
                    default => '',
                } }}
            </flux:heading>
            <flux:input wire:model="value" :label="match ($action) {
                'mkdir', 'newfile' => __('Name'),
                'rename', 'copy' => __('New path (relative to this folder, or starting with /)'),
                'chmod' => __('Mode (octal, e.g. 644 for files, 755 for folders)'),
                'compress' => __('Archive name (.zip or .tar.gz)'),
                'extract' => __('Extract into folder'),
                default => '',
            }" data-test="action-value" />
            @if (in_array($action, ['rename', 'extract'], true))
                <flux:checkbox wire:model="overwrite" :label="__('Replace existing files')" />
            @endif
            @if ($error)
                <flux:callout variant="danger" icon="exclamation-triangle">{{ $error }}</flux:callout>
            @endif
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                <flux:button type="submit" variant="primary">{{ __('OK') }}</flux:button>
            </div>
        </form>
    </flux:modal>

    <flux:modal name="file-upload" class="max-w-lg">
        <form wire:submit="uploadFiles" class="space-y-4">
            <flux:heading size="lg">{{ __('Upload into :p', ['p' => $path]) }}</flux:heading>
            <x-upload-guard>
                <flux:input type="file" wire:model="uploads" multiple :label="__('Files (up to :n MB each)', ['n' => $maxUploadMb])" />
            </x-upload-guard>
            @if (auth()->user()->isAdmin() && \App\Support\UploadLimit::phpLimitsTooLow())
                <flux:text size="sm" class="text-amber-700 dark:text-amber-400" data-test="php-limit">{{ \App\Support\UploadLimit::phpNote() }}</flux:text>
            @endif
            <flux:error name="uploads" />
            <flux:error name="uploads.*" />
            <flux:checkbox wire:model="uploadOverwrite" :label="__('Replace files with the same name')" />
            @if ($error)
                <flux:callout variant="danger" icon="exclamation-triangle">{{ $error }}</flux:callout>
            @endif
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                <flux:button type="submit" variant="primary" wire:loading.attr="disabled" wire:target="uploads">{{ __('Upload') }}</flux:button>
            </div>
        </form>
    </flux:modal>

    <flux:modal name="file-delete" class="max-w-lg">
        <div class="space-y-4">
            <flux:heading size="lg">{{ trans_choice('Delete :n item?|Delete :n items?', count($selected), ['n' => count($selected)]) }}</flux:heading>
            <flux:text>{{ __('Folders are deleted with everything in them. This cannot be undone (backups can bring files back).') }}</flux:text>
            <ul class="max-h-48 overflow-auto font-mono text-sm">
                @foreach ($selected as $s)
                    <li>{{ $s }}</li>
                @endforeach
            </ul>
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                <flux:button variant="danger" wire:click="deleteSelected">{{ __('Delete') }}</flux:button>
            </div>
        </div>
    </flux:modal>
</div>
