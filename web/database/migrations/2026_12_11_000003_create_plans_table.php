<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

return new class extends Migration
{
    public function up(): void
    {
        Schema::create('plans', function (Blueprint $table) {
            $table->id();
            $table->string('name', 64)->unique();
            $table->string('description', 255)->nullable();
            // null: no limit
            $table->unsignedInteger('max_sites')->nullable();
            $table->unsignedInteger('max_databases')->nullable();
            $table->unsignedInteger('max_mailboxes')->nullable();
            $table->unsignedInteger('max_mailbox_mb')->nullable();
            $table->unsignedInteger('max_cron_jobs')->nullable();
            $table->unsignedInteger('max_apps')->nullable();
            // the resource limits of every system account of a customer;
            // null leaves them as they are (server defaults or set by hand)
            $table->json('limits')->nullable();
            $table->timestamps();
        });
        Schema::table('users', function (Blueprint $table) {
            $table->foreignId('plan_id')->nullable()->after('role')->constrained('plans')->restrictOnDelete();
        });
    }

    public function down(): void
    {
        Schema::table('users', function (Blueprint $table) {
            $table->dropConstrainedForeignId('plan_id');
        });
        Schema::dropIfExists('plans');
    }
};
