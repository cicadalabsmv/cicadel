Rails.application.routes.draw do
  namespace :api do
    namespace :v1 do
      resources :chirps, only: %i[index show]
    end
  end

  match "/404", to: "api/v1/errors#not_found", via: :all
  match "*unmatched", to: "api/v1/errors#not_found", via: :all
end
