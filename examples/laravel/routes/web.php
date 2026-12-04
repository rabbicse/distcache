<?php

use App\Jobs\RecordVisit;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Facades\RateLimiter;
use Illuminate\Support\Facades\Route;

// Cache: the closure runs once, then the value comes from the Redis cache store for 60s.
Route::get('/cache', fn () => Cache::remember('greeting', 60, fn () => 'hello from '.gethostname()));

// Session: stored in Redis (SESSION_DRIVER=redis).
Route::get('/visit', function () {
    $count = session('count', 0) + 1;
    session(['count' => $count]);

    return ['count' => $count];
});

// Queue: enqueue a job on the Redis queue; `php artisan queue:work` runs it.
Route::get('/enqueue/{page}', function (string $page) {
    RecordVisit::dispatch($page);

    return ['queued' => $page];
});

// Rate limiting: 3 hits per minute per client, counted in Redis.
Route::get('/limited', function () {
    $allowed = RateLimiter::attempt('limited:'.request()->ip(), 3, fn () => true, 60);

    return response()->json(['allowed' => $allowed], $allowed ? 200 : 429);
});
