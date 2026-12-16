<?php

namespace Tests;

use Illuminate\Foundation\Testing\TestCase as BaseTestCase;
use Predis\Client;

abstract class TestCase extends BaseTestCase
{
    /** A client without Laravel's key prefix, for looking at what Laravel really stored. */
    protected function rawRedis(int $database = 0): Client
    {
        return new Client([
            'host' => config('database.redis.default.host'),
            'port' => config('database.redis.default.port'),
            'password' => config('database.redis.default.password'),
            'database' => $database,
        ]);
    }

    /** Delete every key this example wrote (all start with ex:laravel:), in both databases used. */
    protected function cleanKeys(): void
    {
        foreach ([0, 1] as $db) {
            $raw = $this->rawRedis($db);
            foreach ($raw->keys('ex:laravel:*') as $key) {
                $raw->del($key);
            }
        }
    }

    protected function setUp(): void
    {
        parent::setUp();
        $this->cleanKeys();
    }

    protected function tearDown(): void
    {
        $this->cleanKeys();
        parent::tearDown();
    }
}
