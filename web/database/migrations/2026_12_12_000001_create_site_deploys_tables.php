<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

return new class extends Migration
{
    public function up(): void
    {
        // a site published from a Git repository
        Schema::create('site_deploys', function (Blueprint $table) {
            $table->id();
            $table->foreignId('domain_id')->unique()->constrained('domains')->cascadeOnDelete();
            $table->string('repo', 500);
            $table->string('branch', 200)->default('main');
            $table->text('build_script')->nullable();
            $table->json('shared')->nullable();
            $table->unsignedTinyInteger('keep_releases')->default(5);
            $table->unsignedSmallInteger('build_timeout')->default(20); // minutes
            $table->string('health_path', 200)->nullable();
            $table->boolean('auto_deploy')->default(false);
            // the webhook's address holds hook_id; the secret signs its requests
            $table->string('hook_id', 40)->unique();
            $table->text('webhook_secret');
            $table->text('public_key')->nullable();
            $table->string('key_fingerprint')->nullable();
            $table->json('host_keys')->nullable();
            $table->timestamps();
        });

        Schema::create('deployments', function (Blueprint $table) {
            $table->id();
            $table->foreignId('domain_id')->constrained('domains')->cascadeOnDelete();
            $table->foreignId('requested_by')->nullable()->constrained('users')->nullOnDelete();
            $table->string('trigger', 16); // manual, webhook, api, redeploy
            $table->string('status', 16)->index(); // queued, running, succeeded, failed, interrupted
            $table->string('branch', 200);
            $table->string('commit', 40)->nullable(); // requested (redeploy), then deployed
            $table->string('message', 200)->nullable();
            $table->string('release', 60)->nullable();
            $table->string('previous', 60)->nullable();
            $table->boolean('rolled_back')->default(false);
            $table->text('error')->nullable();
            $table->json('warnings')->nullable();
            $table->timestamp('started_at')->nullable();
            $table->timestamp('finished_at')->nullable();
            $table->timestamps();
            $table->index(['domain_id', 'id']);
        });
    }

    public function down(): void
    {
        Schema::dropIfExists('deployments');
        Schema::dropIfExists('site_deploys');
    }
};
