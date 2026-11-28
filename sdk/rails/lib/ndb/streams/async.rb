# frozen_string_literal: true

module Ndb
  module Streams
    # Async mode: the consumers run as threads in the Rails server process,
    # with no second process and no Puma plugin. The Railtie calls #boot.
    #
    #   # config/ndb.yml
    #   production:
    #     streams:
    #       mode: async   # the default; off on a web that has its own `ndb streams`
    #
    # NDB_STREAMS_MODE wins over the file. The default is off in the test
    # env. It runs only in a server process (`rails server`, `puma`): never
    # in a console, a rake task or `ndb streams`. With Puma workers, it runs
    # in each worker and not in the master.
    module Async
      MODES = %w[async off].freeze

      # Seconds that a stop waits for the current entries.
      STOP_TIMEOUT = 30

      WORKER = "puma: cluster worker"

      # How long a new Puma worker may take to set its title, which holds
      # its index (Puma sets it right after the fork).
      TITLE_WAIT = 2

      class << self
        attr_reader :runner

        # "async" or "off".
        def mode(env = ENV, settings: Streams.settings, rails_env: self.rails_env)
          value = env["NDB_STREAMS_MODE"].to_s.strip
          value = settings["mode"].to_s.strip if value.empty?

          return rails_env == "test" ? "off" : "async" if value.empty?
          return value if MODES.include?(value)

          raise ConfigurationError, "the streams mode must be async or off, not #{value.inspect} (NDB_STREAMS_MODE or streams.mode in config/ndb.yml)"
        end

        # :now, :after_fork (a Puma master that forks workers), or nil (not
        # a server process).
        def plan(server: rails_server?, puma: puma_options, program: $PROGRAM_NAME)
          return nil unless server || puma
          return :now if puma.nil? || puma[:workers].to_i.zero? || program.to_s.start_with?(WORKER)

          :after_fork
        end

        # Starts the consumers when the mode and the process say so.
        def boot(mode: self.mode, plan: self.plan)
          return nil if mode == "off"

          case plan
          when :now then start
          when :after_fork then ActiveSupport::ForkTracker.after_fork { start_in_worker }
          end

          nil
        end

        # Starts a runner in the background, with a client of its own. A
        # second start stops the first runner.
        def start(**options)
          stop

          at_exit { stop } unless @at_exit
          @at_exit = true

          @runner = Streams.runner(own_client: true, warn_empty: false, consumer: consumer_name, **options)
          @runner.run_async

          @runner
        end

        # Each thread ends its current entry. True when all ended in time.
        def stop(timeout = STOP_TIMEOUT)
          runner = @runner

          return true unless runner

          @runner = nil

          runner.stop
          runner.join(timeout)
        end

        # The base of the consumer names: NDB_CONSUMER (or the hostname), and
        # in a Puma worker its index ("web-1-w0"), so two workers of one host
        # are two consumers. The index does not change at a restart.
        def consumer_name(program = $PROGRAM_NAME, base: Runner.consumer_base)
          index = program.to_s[/\A#{WORKER} (\d+):/o, 1]

          index ? "#{base}-w#{index}" : base
        end

        def rails_env
          return ::Rails.env.to_s if defined?(::Rails) && ::Rails.respond_to?(:env)

          ENV["RAILS_ENV"] || ENV["RACK_ENV"] || "development"
        end

        private

        # After the fork, Puma sets the title of the worker; wait for it,
        # in a thread, so that the fork does not wait.
        def start_in_worker
          Thread.new do
            deadline = Process.clock_gettime(Process::CLOCK_MONOTONIC) + TITLE_WAIT

            sleep 0.01 until $PROGRAM_NAME.start_with?(WORKER) || Process.clock_gettime(Process::CLOCK_MONOTONIC) > deadline

            start
          end
        end

        def rails_server?
          defined?(::Rails::Server) ? true : false
        end

        def puma_options
          return nil unless defined?(::Puma) && ::Puma.respond_to?(:cli_config) && ::Puma.cli_config

          ::Puma.cli_config.options
        end
      end
    end
  end
end
