Rails.application.routes.draw do
  get "up" => "rails/health#show", as: :rails_health_check

  get "cache", to: "demo#cache"
  get "visit", to: "demo#visit"
  get "enqueue/:n", to: "demo#enqueue"
  get "limited", to: "demo#limited"
end
