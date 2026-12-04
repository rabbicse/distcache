<?php

namespace App\Jobs;

use Illuminate\Contracts\Queue\ShouldQueue;
use Illuminate\Foundation\Queue\Queueable;
use Illuminate\Support\Facades\Cache;

/** A queued job: the web request only enqueues it, a worker runs it later. */
class RecordVisit implements ShouldQueue
{
    use Queueable;

    public function __construct(public string $page) {}

    public function handle(): void
    {
        Cache::increment("visits:{$this->page}");
    }
}
