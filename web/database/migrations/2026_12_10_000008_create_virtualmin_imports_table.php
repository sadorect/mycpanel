<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

return new class extends Migration
{
    public function up(): void
    {
        Schema::create('virtualmin_imports', function (Blueprint $table) {
            $table->id();
            $table->string('agent_id', 32)->unique(); // the agent's import id
            $table->string('file');
            $table->unsignedBigInteger('size_bytes')->default(0);
            $table->foreignId('user_id')->nullable()->constrained()->nullOnDelete();
            // analyzing, analyzed, previewing, applying, applied, failed,
            // rolling_back, rolled_back, rollback_failed
            $table->string('status', 16);
            $table->string('action', 10)->nullable(); // the queued job: analyze, preview, apply, rollback
            $table->json('choices')->nullable(); // the admin's decisions (accounts, owners, domains)
            $table->json('plan')->nullable();    // the last preview's steps
            $table->json('result')->nullable();  // the agent's apply result
            $table->json('created')->nullable(); // panel rows made by the apply: domains, databases
            $table->text('error')->nullable();
            $table->timestamps();
        });
    }

    public function down(): void
    {
        Schema::dropIfExists('virtualmin_imports');
    }
};
