<?php

namespace Tests\Feature;

use App\Enums\DomainStatus;
use App\Models\AuditLog;
use App\Models\Domain;
use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Http\UploadedFile;
use Illuminate\Support\Facades\Http;
use Livewire\Livewire;
use Tests\TestCase;

class FileManagerTest extends TestCase
{
    use RefreshDatabase;

    private function site(User $owner, string $user = 'shop'): Domain
    {
        $d = Domain::create(['domain' => $user.'.com', 'owner_id' => $owner->id, 'system_user' => $user]);
        $d->forceFill(['status' => DomainStatus::Active])->save();

        return $d;
    }

    private function listing(string $path = '/'): array
    {
        return ['path' => $path, 'entries' => [
            ['name' => 'domains', 'path' => '/domains', 'type' => 'dir', 'size' => 0, 'mode' => '0755', 'mtime' => 1700000000000000000],
            ['name' => 'notes.txt', 'path' => '/notes.txt', 'type' => 'file', 'size' => 12, 'mode' => '0644', 'mtime' => 1700000000000000000],
            ['name' => 'wp.zip', 'path' => '/wp.zip', 'type' => 'file', 'size' => 5000, 'mode' => '0644', 'mtime' => 1700000000000000000],
            ['name' => 'out', 'path' => '/out', 'type' => 'link', 'link' => '/etc', 'link_type' => 'broken', 'size' => 4, 'mode' => '0777', 'mtime' => 1700000000000000000],
        ]];
    }

    /** One fake for every agent file route; $calls collects what was sent. */
    private function fakeAgent(array $overrides = []): void
    {
        Http::fake(['agent/v1/files*' => function (Request $r) use ($overrides) {
            $path = parse_url($r->url(), PHP_URL_PATH);
            if (isset($overrides[$path])) {
                return $overrides[$path]($r);
            }

            return match ($path) {
                '/v1/files' => Http::response($this->listing()),
                '/v1/files/read' => Http::response("hello\nworld\n", 200, ['X-Mtime' => '1700000000000000123']),
                '/v1/files/write' => Http::response(['status' => 'done', 'entry' => ['mtime' => 1700000000000000999]]),
                '/v1/files/stat' => Http::response(['type' => 'file', 'size' => 12, 'mode' => '0640']),
                default => Http::response(['status' => 'done', 'count' => 2]),
            };
        }]);
    }

    public function test_owner_browses_their_home_only(): void
    {
        $this->fakeAgent();
        $owner = User::factory()->create();
        $this->site($owner);
        $this->site(User::factory()->create(), 'other');

        Livewire::actingAs($owner)->withQueryParams(['account' => 'other'])->test('pages::files')
            ->assertSet('account', 'shop') // someone else's account is never opened
            ->assertSee('notes.txt')->assertSee('→ /etc')->assertSee('broken')
            ->call('open', '/domains/../domains/x')->assertSet('path', '/domains/x')
            ->set('account', 'other')->assertForbidden();

        Http::assertSent(fn (Request $r) => str_contains($r->url(), '/v1/files?') && $r['user'] === 'shop' && $r['path'] === '/domains/x');
        Http::assertNotSent(fn (Request $r) => ($r['user'] ?? null) === 'other');
        $this->actingAs($owner)->get(route('files'))->assertOk();
    }

    public function test_edit_and_save_with_conflict_detection(): void
    {
        $this->fakeAgent();
        $owner = User::factory()->create();
        $this->site($owner);

        Livewire::actingAs($owner)->test('pages::files')
            ->call('edit', '/notes.txt')->assertSet('editPath', '/notes.txt')->assertSet('content', "hello\nworld\n")
            ->set('content', "hello\nthere\n")->call('save')->assertHasNoErrors()
            ->assertSet('editMtime', 1700000000000000999);

        Http::assertSent(fn (Request $r) => str_contains($r->url(), '/v1/files/write?') && str_contains($r->url(), 'expect_mtime=1700000000000000123')
            && str_contains($r->url(), 'overwrite=1') && $r->body() === "hello\nthere\n" && $r->header('Content-Type')[0] === 'application/octet-stream');
        $this->assertSame(1, AuditLog::where('event', 'files.edited')->count());
    }

    public function test_a_changed_file_is_reported_not_overwritten(): void
    {
        $this->fakeAgent(['/v1/files/write' => fn () => Http::response(['error' => '/notes.txt was changed since you opened it'], 409)]);
        $owner = User::factory()->create();
        $this->site($owner);

        Livewire::actingAs($owner)->test('pages::files')->call('edit', '/notes.txt')->call('save')
            ->assertSet('error', fn ($e) => str_contains($e, 'changed since you opened it'));
        $this->assertSame(0, AuditLog::where('event', 'files.edited')->count());
    }

    public function test_binary_files_are_not_opened_in_the_editor(): void
    {
        $this->fakeAgent(['/v1/files/read' => fn () => Http::response("\x7fELF\x00\x01", 200, ['X-Mtime' => '1'])]);
        $owner = User::factory()->create();
        $this->site($owner);

        Livewire::actingAs($owner)->test('pages::files')->call('edit', '/notes.txt')
            ->assertSet('editPath', null)->assertSet('error', fn ($e) => str_contains($e, 'not a text file'));
    }

    public function test_folder_operations(): void
    {
        $this->fakeAgent();
        $owner = User::factory()->create();
        $this->site($owner);

        $c = Livewire::actingAs($owner)->test('pages::files')
            ->call('ask', 'mkdir')->set('value', 'uploads')->call('perform')
            ->call('ask', 'rename', '/notes.txt')->assertSet('value', '/notes.txt')->set('value', 'domains/notes.txt')->call('perform')
            ->call('ask', 'chmod', '/notes.txt')->assertSet('value', '0640')->set('value', '9x')->call('perform')->assertHasErrors('value')
            ->set('value', '600')->call('perform')->assertHasNoErrors()
            ->call('ask', 'mkdir')->set('value', '../evil')->call('perform')->assertStatus(422);

        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/files/op') && $r['op'] === 'mkdir' && $r['path'] === '/uploads');
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/files/op') && $r['op'] === 'rename' && $r['to'] === '/domains/notes.txt');
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/files/op') && $r['op'] === 'chmod' && $r['mode'] === 0600);
    }

    public function test_long_operations_run_as_jobs(): void
    {
        $this->fakeAgent(['/v1/files/op' => fn (Request $r) => Http::response($r['op'] === 'extract'
            ? ['status' => 'done', 'count' => 10, 'skipped' => ['wordpress/evil (symbolic link pointing outside the folder)']]
            : ['status' => 'done', 'count' => 2])]);
        $owner = User::factory()->create();
        $this->site($owner);

        Livewire::actingAs($owner)->test('pages::files')
            ->set('selected', ['/notes.txt', '/domains'])->call('deleteSelected')
            ->assertSet('pending', null)->assertSet('selected', [])
            ->call('ask', 'extract', '/wp.zip')->assertSet('value', '/')->call('perform')->assertSet('pending', null)
            ->set('selected', ['/domains'])->call('ask', 'compress')->assertSet('value', 'domains.zip')->call('perform');

        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/files/op') && $r['op'] === 'delete' && $r['paths'] === ['/notes.txt', '/domains']);
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/files/op') && $r['op'] === 'extract' && $r['to'] === '/');
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/files/op') && $r['op'] === 'compress' && $r['to'] === '/domains.zip');
        $this->assertSame(1, AuditLog::where('event', 'files.delete')->count());
        $this->assertSame(1, AuditLog::where('event', 'files.extract')->count());
    }

    public function test_failed_operation_shows_the_agents_reason(): void
    {
        $this->fakeAgent(['/v1/files/op' => fn () => Http::response(['error' => 'these already exist (choose overwrite to replace them): /wordpress/index.php'], 409)]);
        $owner = User::factory()->create();
        $this->site($owner);

        Livewire::actingAs($owner)->test('pages::files')->call('ask', 'extract', '/wp.zip')->call('perform')
            ->assertSet('pending', null)->assertSet('error', fn ($e) => str_contains($e, 'already exist'));
    }

    public function test_uploads_are_streamed_to_the_agent(): void
    {
        $this->fakeAgent();
        $owner = User::factory()->create();
        $this->site($owner);

        Livewire::actingAs($owner)->test('pages::files')->call('open', '/domains')
            ->set('uploads', [UploadedFile::fake()->createWithContent('logo.png', 'PNGDATA')])
            ->set('uploadOverwrite', true)->call('uploadFiles')->assertHasNoErrors();

        Http::assertSent(fn (Request $r) => str_contains($r->url(), '/v1/files/write?') && str_contains($r->url(), 'path=%2Fdomains%2Flogo.png') && str_contains($r->url(), 'overwrite=1') && $r->body() === 'PNGDATA');
        $this->assertSame(1, AuditLog::where('event', 'files.uploaded')->count());
    }

    public function test_download_is_limited_to_own_accounts(): void
    {
        $this->fakeAgent(['/v1/files/stat' => fn () => Http::response(['type' => 'dir', 'size' => 0])]);
        $owner = User::factory()->create();
        $this->site($owner);
        $this->site(User::factory()->create(), 'other');

        $this->actingAs($owner)->get(route('files.download', ['account' => 'other', 'path' => '/x']))->assertForbidden();
        $this->actingAs($owner)->get(route('files.download', ['account' => 'shop', 'path' => '/domains']))->assertNotFound();
        $this->actingAs($owner)->get(route('files.download', ['account' => 'shop', 'path' => 'relative']))->assertNotFound();
    }

    public function test_agent_without_files_says_how_to_enable(): void
    {
        Http::fake(['agent/v1/files*' => Http::response(['error' => 'not enabled'], 503)]);
        $owner = User::factory()->create();
        $this->site($owner);
        Livewire::actingAs($owner)->test('pages::files')->assertSee('--files');
    }

    public function test_admin_reaches_every_account(): void
    {
        $this->fakeAgent();
        $this->site(User::factory()->create(), 'other');
        Livewire::actingAs(User::factory()->admin()->create())->test('pages::files')->assertSet('account', 'other')->assertSee('notes.txt');
    }
}
