<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

return new class extends Migration
{
    public function up(): void
    {
        Schema::create('backup_schedules', function (Blueprint $table) {
            $table->id();
            // null: every active site
            $table->foreignId('domain_id')->nullable()->constrained()->cascadeOnDelete();
            $table->string('destination', 8)->default('local');
            $table->string('frequency', 8)->default('daily'); // daily, weekly
            $table->unsignedTinyInteger('hour')->default(3);
            $table->unsignedTinyInteger('weekday')->nullable(); // 0 = Sunday, weekly only
            $table->unsignedSmallInteger('keep')->default(7);
            $table->boolean('include_databases')->default(true);
            $table->boolean('enabled')->default(true);
            $table->timestamp('last_run_at')->nullable();
            $table->timestamps();
        });

        Schema::create('backup_runs', function (Blueprint $table) {
            $table->id();
            $table->foreignId('domain_id')->constrained()->cascadeOnDelete();
            $table->foreignId('schedule_id')->nullable()->constrained('backup_schedules')->nullOnDelete();
            $table->foreignId('user_id')->nullable()->constrained()->nullOnDelete();
            $table->string('kind', 8); // backup, restore
            $table->string('destination', 8);
            $table->string('status', 10)->default('queued'); // queued, running, done, failed
            $table->string('backup_id', 20)->nullable();
            $table->unsignedBigInteger('size_bytes')->nullable();
            $table->json('details')->nullable();
            $table->text('error')->nullable();
            $table->timestamp('started_at')->nullable();
            $table->timestamp('finished_at')->nullable();
            $table->timestamps();
            $table->index(['domain_id', 'created_at']);
        });
    }

    public function down(): void
    {
        Schema::dropIfExists('backup_runs');
        Schema::dropIfExists('backup_schedules');
    }
};
