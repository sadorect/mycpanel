<?php

namespace Tests\Feature;

use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Tests\TestCase;

/** The browser learns Reverb's key (and only overrides of its address) from the page, not the build. */
class ReverbMetaTest extends TestCase
{
    use RefreshDatabase;

    public function test_the_page_carries_reverbs_key_when_broadcasting_over_reverb(): void
    {
        $user = User::factory()->create();
        config(['broadcasting.default' => 'log']);
        $this->actingAs($user)->get(route('dashboard'))->assertDontSee('name="reverb"', false);

        config(['broadcasting.default' => 'reverb', 'broadcasting.connections.reverb.key' => 'pubkey123', 'broadcasting.connections.reverb.secret' => 'topsecret']);
        $this->actingAs($user)->get(route('dashboard'))
            ->assertSee('<meta name="reverb" content="{&quot;key&quot;:&quot;pubkey123&quot;}">', false)
            ->assertDontSee('topsecret');

        config(['mycpanel.reverb_public' => ['host' => 'localhost', 'port' => '8081', 'scheme' => 'http']]);
        $this->actingAs($user)->get(route('dashboard'))->assertSee('&quot;port&quot;:&quot;8081&quot;', false);
    }
}
