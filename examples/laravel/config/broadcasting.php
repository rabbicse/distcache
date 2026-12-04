<?php

// Minimal broadcasting config: the Redis broadcaster publishes events with PUBLISH.
return [
    'default' => env('BROADCAST_CONNECTION', 'null'),

    'connections' => [
        'redis' => [
            'driver' => 'redis',
            'connection' => env('BROADCAST_REDIS_CONNECTION', 'default'),
        ],
        'null' => [
            'driver' => 'null',
        ],
    ],
];
