<?php

namespace Tests\Feature;

use App\Enums\DomainStatus;
use App\Models\AuditLog;
use App\Models\Domain;
use App\Models\HostedDatabase;
use App\Models\User;
use App\Models\VirtualminImport;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Http\UploadedFile;
use Illuminate\Support\Facades\Http;
use Illuminate\Support\Facades\Queue;
use Livewire\Livewire;
use Tests\TestCase;

class VirtualminImportTest extends TestCase
{
    use RefreshDatabase;

    private const ID = '20261210-120000-abcdef';

    private array $state = ['status' => 'uploaded'];

    private function analysis(): array
    {
        return ['id' => self::ID, 'file' => 'example.com.tar.gz', 'notes' => ['cron management is off on this agent'],
            'accounts' => [['virtualmin_user' => 'example', 'user' => 'example', 'domains' => ['example.com', 'blog.example.com']]],
            'domains' => [
                ['domain' => 'blog.example.com', 'kind' => 'sub-server', 'php' => true, 'web_dir' => '', 'files' => 3, 'bytes' => 300, 'databases' => [], 'exists' => false, 'import' => true, 'notes' => []],
                ['domain' => 'example.com', 'kind' => 'server', 'php' => true, 'web_dir' => '', 'files' => 120, 'bytes' => 12000,
                    'databases' => [['engine' => 'mysql', 'source' => 'example', 'name' => 'example_example', 'size' => 100]], 'exists' => false, 'import' => true,
                    'cert' => ['names' => ['example.com'], 'not_after' => '2027-01-01T00:00:00Z', 'installable' => true, 'trusted' => true, 'issuer' => 'Sectigo RSA'], 'cron' => [['schedule' => '@daily', 'command' => 'x']],
                    'mailboxes' => ['info@example.com', 'sales@example.com'], 'forwarders' => 3, 'zone_records' => 9,
                    'notes' => ['has an SSL certificate: enable HTTPS']],
                ['domain' => 'alias.example.org', 'kind' => 'alias', 'php' => false, 'exists' => false, 'import' => false, 'databases' => [], 'notes' => ['alias domains are not supported yet']],
            ]];
    }

    private function fakeAgent(bool $failApply = false): void
    {
        Http::fake(function (Request $r) use ($failApply) {
            $path = parse_url($r->url(), PHP_URL_PATH);

            return match (true) {
                $path === '/v1/php' => Http::response(['versions' => ['8.2', '8.3']]),
                $path === '/v1/imports' && $r->method() === 'GET' && isset($r->data()['id']) => Http::response(['id' => self::ID, 'status' => $this->state['status'],
                    'analysis' => $this->state['status'] === 'uploaded' ? null : $this->analysis()]),
                $path === '/v1/imports' => Http::response(['imports' => [], 'incoming' => [['name' => 'big.tar.zst', 'size' => 5000000]], 'incoming_dir' => '/var/lib/mycpanel/imports/incoming']),
                $path === '/v1/imports/upload', $path === '/v1/imports/adopt' => Http::response(['id' => self::ID, 'file' => 'example.com.tar.gz', 'size' => 2048, 'status' => 'uploaded']),
                $path === '/v1/imports/analyze' => tap(Http::response(['id' => self::ID, 'status' => 'analyzed']), fn () => $this->state['status'] = 'analyzed'),
                $path === '/v1/imports/apply' && $r['dry_run'] => Http::response(['status' => 'planned', 'steps' => ['create the site example.com with the new account shop (PHP 8.3)']]),
                $path === '/v1/imports/apply' && $failApply => Http::response(['error' => 'loading example into shop_example: SQL error (everything done was undone)'], 500),
                $path === '/v1/imports/apply' => tap(Http::response(['status' => 'applied', 'files' => 123, 'cron_jobs' => 1, 'mailboxes' => 2, 'messages' => 57, 'zones' => ['example.com'], 'rewritten' => ['example.com: public_html/wp-config.php'],
                    'sites' => [['domain' => 'example.com', 'user' => 'shop', 'php' => '8.3', 'web_dir' => '', 'cert' => ['names' => ['example.com'], 'not_after' => '2027-01-01T00:00:00Z', 'issuer' => 'Sectigo RSA']], ['domain' => 'blog.example.com', 'user' => 'shop', 'php' => '', 'web_dir' => '']],
                    'databases' => [['engine' => 'mysql', 'name' => 'shop_example', 'owner' => 'shop', 'domain' => 'example.com', 'source' => 'example']],
                    'notes' => ['cron jobs were added disabled']]), fn () => $this->state['status'] = 'applied'),
                $path === '/v1/imports/rollback' => tap(Http::response(['id' => self::ID, 'status' => 'rolled_back']), fn () => $this->state['status'] = 'rolled_back'),
                $path === '/v1/imports/delete' => Http::response(['status' => 'deleted']),
                default => Http::response(['error' => 'unexpected '.$path], 500),
            };
        });
    }

    public function test_upload_analyze_choose_preview_apply_and_roll_back(): void
    {
        $this->fakeAgent();
        $admin = User::factory()->admin()->create();
        $owner = User::factory()->create(['username' => 'example']);

        $page = Livewire::actingAs($admin)->test('pages::admin.import')
            ->assertSee('/var/lib/mycpanel/imports/incoming')->assertSee('big.tar.zst')
            ->set('backup', UploadedFile::fake()->createWithContent('example.com.tar.gz', 'archive bytes'))
            ->call('uploadBackup')->assertHasNoErrors();

        $imp = VirtualminImport::sole();
        $this->assertSame('analyzed', $imp->status);
        Http::assertSent(fn (Request $r) => str_contains($r->url(), '/v1/imports/upload?name=example.com.tar.gz') && $r->body() === 'archive bytes');

        // the plan: the account owned by the panel user of the same name, PHP proposed
        $page->assertSee('example.com')->assertSee('example_example')->assertSee('certificate until 2027-01-01')->assertSee('Install its existing certificate')->assertSet('domains.1.cert', true)->assertSet('domains.0.cert', false)
            ->assertSee('alias domains are not supported yet')->assertSee('cron management is off')
            ->assertSet('accounts.0.owner_id', $owner->id)->assertSet('domains.1.php', '8.3')
            ->set('accounts.0.user', 'Bad')->call('preview')->assertHasErrors('accounts.0.user')
            ->assertSee('Bring its mail: 2 mailboxes with their mail and passwords, 3 forwarders')->assertSee('info@example.com, sales@example.com')
            ->assertSee('Host its DNS zone here (9 records')
            ->set('accounts.0.user', 'shop')->set('domains.0.php', '')->set('domains.1.mail', false)
            ->call('preview')->assertHasNoErrors()->assertSee('create the site example.com with the new account shop');
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/imports/apply') && $r['dry_run'] === true && $r['accounts'][0]['user'] === 'shop'
            && $r['domains'][0] === ['domain' => 'blog.example.com', 'import' => true, 'php' => '', 'web_dir' => '', 'cert' => false, 'aliases' => true, 'mail' => true, 'dns' => true]
            && $r['domains'][1]['cert'] === true && $r['domains'][1]['mail'] === false && $r['domains'][1]['dns'] === true
            && $r['accounts'] === [['virtualmin_user' => 'example', 'user' => 'shop']]); // the agent refuses unknown fields

        $page->call('apply')->assertHasNoErrors()->assertSee('wp-config.php')->assertSee('123 files copied')
            ->assertSee('2 mailboxes with 57 messages')->assertSee('DNS zones hosted: example.com');
        $imp->refresh();
        $this->assertSame('applied', $imp->status);
        $site = Domain::where('domain', 'example.com')->sole();
        $this->assertSame([$owner->id, 'shop', '8.3', DomainStatus::Active], [$site->owner_id, $site->system_user, $site->php_version, $site->status]);
        $this->assertNull(Domain::where('domain', 'blog.example.com')->sole()->php_version);
        $this->assertSame([true, 'upload', ['example.com'], '2027-01-01'], [$site->https, $site->cert_method, $site->cert_names, $site->cert_expires_at->toDateString()]);
        $this->assertFalse(Domain::where('domain', 'blog.example.com')->sole()->https);
        $page->assertSee('HTTPS with its existing certificate');
        $this->assertSame($owner->id, HostedDatabase::where('name', 'shop_example')->sole()->owner_id);
        $this->assertSame(['example.com', 'blog.example.com'], AuditLog::where('event', 'import.applied')->sole()->metadata['sites']);

        $page->call('rollback', $imp->id);
        $this->assertSame('rolled_back', $imp->refresh()->status);
        $this->assertSame(0, Domain::count());
        $this->assertSame(0, HostedDatabase::count());
        $this->assertTrue(AuditLog::where('event', 'import.rolled_back')->exists());

        $page->call('remove', $imp->id);
        $this->assertSame(0, VirtualminImport::count());
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/imports/delete') && $r['id'] === self::ID);
    }

    public function test_a_failed_apply_can_be_retried_and_existing_sites_are_refused(): void
    {
        $this->fakeAgent(failApply: true);
        $admin = User::factory()->admin()->create();
        $page = Livewire::actingAs($admin)->test('pages::admin.import')->call('adopt', 'big.tar.zst');
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/imports/adopt') && $r['name'] === 'big.tar.zst');

        $page->call('apply')->assertSee('nothing it started was left behind')->assertSee('SQL error');
        $imp = VirtualminImport::sole();
        $this->assertSame('analyzed', $imp->status);
        $this->assertSame(0, Domain::count());
        $this->assertTrue(AuditLog::where('event', 'import.apply_failed')->exists());

        // a site that is already in the panel cannot be imported over
        $d = Domain::create(['domain' => 'blog.example.com', 'owner_id' => $admin->id, 'system_user' => 'other']);
        $d->forceFill(['status' => DomainStatus::Active])->save();
        $page->set('domains.0.import', true)->call('apply')->assertHasErrors('domains.0.import');

        $page->set('domains.0.import', false)->set('domains.1.import', false)->call('apply')->assertHasErrors('domains');
    }

    public function test_the_plan_appears_when_a_queued_analysis_finishes(): void
    {
        $this->fakeAgent();
        Queue::fake();
        $admin = User::factory()->admin()->create();
        $page = Livewire::actingAs($admin)->test('pages::admin.import')->call('adopt', 'big.tar.zst')
            ->assertSee('Reading the whole backup')->assertSet('accounts', []);
        // the worker finishes the analysis meanwhile
        $this->state['status'] = 'analyzed';
        VirtualminImport::sole()->forceFill(['status' => 'analyzed', 'action' => null])->save();
        $page->call('refreshPlan')->assertSet('accounts.0.user', 'example')->assertSet('domains.1.domain', 'example.com')
            ->assertSee('Preview the steps');
    }

    public function test_only_admins(): void
    {
        $this->fakeAgent();
        $this->actingAs(User::factory()->create())->get(route('admin.import'))->assertForbidden();
        $this->actingAs(User::factory()->admin()->create())->get(route('admin.import'))->assertOk()->assertSee('Import from Virtualmin');
    }
}
