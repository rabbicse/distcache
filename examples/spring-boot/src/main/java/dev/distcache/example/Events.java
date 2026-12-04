package dev.distcache.example;

import java.util.List;
import java.util.concurrent.CopyOnWriteArrayList;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.data.redis.connection.RedisConnectionFactory;
import org.springframework.data.redis.core.StringRedisTemplate;
import org.springframework.data.redis.listener.ChannelTopic;
import org.springframework.data.redis.listener.RedisMessageListenerContainer;
import org.springframework.data.redis.listener.adapter.MessageListenerAdapter;
import org.springframework.data.redis.serializer.StringRedisSerializer;
import org.springframework.stereotype.Component;

/** Pub/sub: a RedisMessageListenerContainer delivers messages to Receiver. */
@Configuration
public class Events {
    public static final String CHANNEL = "ex:spring:events";

    @Bean
    RedisMessageListenerContainer listenerContainer(RedisConnectionFactory cf, Receiver receiver) {
        var container = new RedisMessageListenerContainer();
        container.setConnectionFactory(cf);
        var adapter = new MessageListenerAdapter(receiver, "onMessage");
        adapter.setSerializer(new StringRedisSerializer()); // payloads are plain strings, not JDK-serialized
        adapter.afterPropertiesSet();
        container.addMessageListener(adapter, new ChannelTopic(CHANNEL));
        return container;
    }

    @Component
    public static class Receiver {
        private final List<String> received = new CopyOnWriteArrayList<>();

        public void onMessage(String message) {
            received.add(message);
        }

        public List<String> received() {
            return received;
        }
    }

    @Component
    public static class Publisher {
        private final StringRedisTemplate redis;

        public Publisher(StringRedisTemplate redis) {
            this.redis = redis;
        }

        /** Returns the number of subscribers that got the message. */
        public long publish(String message) {
            Long n = redis.convertAndSend(CHANNEL, message);
            return n == null ? 0 : n;
        }
    }
}
