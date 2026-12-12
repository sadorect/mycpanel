<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

return new class extends Migration
{
    public function up(): void
    {
        Schema::create('site_stagings', function (Blueprint $table) {
            $table->id();
            // the live site: one staging copy each
            $table->foreignId('domain_id')->unique()->constrained('domains')->cascadeOnDelete();
            $table->foreignId('staging_domain_id')->nullable()->constrained('domains')->nullOnDelete();
            $table->foreignId('owner_id')->nullable()->constrained('users')->nullOnDelete();
            $table->foreignId('requested_by')->nullable()->constrained('users')->nullOnDelete();
            $table->string('host');
            $table->string('status', 16)->index(); // creating, ready, pushing, deleting, failed
            // [{engine, live, staging}]
            $table->json('databases')->nullable();
            // config files whose database settings were rewritten (relative to the site folder)
            $table->json('config_files')->nullable();
            $table->boolean('dns_record')->default(false);
            $table->string('auth_user', 64)->nullable();
            // the copy's password, encrypted, until its owner has seen it once
            $table->text('auth_password')->nullable();
            $table->json('notes')->nullable();
            $table->json('last_push')->nullable();
            $table->timestamp('pushed_at')->nullable();
            $table->text('error')->nullable();
            $table->timestamps();
        });
    }

    public function down(): void
    {
        Schema::dropIfExists('site_stagings');
    }
};
