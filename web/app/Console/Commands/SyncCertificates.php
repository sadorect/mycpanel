<?php

namespace App\Console\Commands;

use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use App\Services\CertificateSync;
use Illuminate\Console\Command;

class SyncCertificates extends Command
{
    protected $signature = 'mycpanel:sync-certificates';

    protected $description = 'Refresh certificate expiry/renewal status from the agent and flag certificates needing attention';

    public function handle(AgentClient $agent, CertificateSync $sync): int
    {
        try {
            $attention = $sync->refresh($agent);
        } catch (AgentException $e) {
            $this->error('Agent unreachable: '.$e->getMessage());

            return self::FAILURE;
        }
        foreach ($attention as $d) {
            $this->warn("Certificate for $d needs attention");
        }
        $this->info('Certificates synced.');

        return self::SUCCESS;
    }
}
