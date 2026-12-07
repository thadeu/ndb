# frozen_string_literal: true

require "streams_helper"

class StreamsAsyncTest < Minitest::Test
  include StreamsTestHelpers

  Async = Ndb::Streams::Async

  def teardown
    Async.stop(10)

    super
  end

  # The mode

  def test_the_mode_is_async_except_in_the_test_env
    assert_equal "async", Async.mode({}, settings: {}, rails_env: "production")
    assert_equal "async", Async.mode({}, settings: {}, rails_env: "development")
    assert_equal "off", Async.mode({}, settings: {}, rails_env: "test")
  end

  def test_the_env_wins_over_ndb_yml
    assert_equal "off", Async.mode({}, settings: { "mode" => "off" }, rails_env: "production")
    assert_equal "async", Async.mode({}, settings: { "mode" => "async" }, rails_env: "test")
    assert_equal "off", Async.mode({ "NDB_STREAMS_MODE" => "off" }, settings: { "mode" => "async" }, rails_env: "production")
  end

  def test_a_wrong_mode_is_an_error
    error = assert_raises(Ndb::Streams::ConfigurationError) do
      Async.mode({ "NDB_STREAMS_MODE" => "external" }, settings: {}, rails_env: "production")
    end

    assert_match "async or off", error.message
  end

  # Where it runs

  def test_it_runs_only_in_a_server_process
    assert_nil Async.plan(server: false, puma: nil, program: "bin/rails")
    assert_equal :now, Async.plan(server: true, puma: nil, program: "bin/rails")
    assert_equal :now, Async.plan(server: false, puma: { workers: 0 }, program: "puma 8.0.2")
  end

  def test_with_puma_workers_it_runs_in_each_worker_and_not_in_the_master
    assert_equal :after_fork, Async.plan(server: false, puma: { workers: 2 }, program: "puma 8.0.2 (tcp://0.0.0.0:3000)")
    assert_equal :now, Async.plan(server: false, puma: { workers: 2 }, program: "puma: cluster worker 0: 12 [app]")
  end

  def test_each_puma_worker_has_a_consumer_name_of_its_own
    assert_equal "web-1", Async.consumer_name("bin/rails", base: "web-1")
    assert_equal "web-1-w0", Async.consumer_name("puma: cluster worker 0: 12 [app]", base: "web-1")
    assert_equal "web-1-w3", Async.consumer_name("puma: cluster worker 3: 12", base: "web-1")
  end

  def test_boot_does_nothing_when_the_mode_is_off_or_not_a_server
    assert_nil Async.boot(mode: "off", plan: :now)
    assert_nil Async.boot(mode: "async", plan: nil)
    assert_nil Async.runner
  end

  # The runner

  def test_it_runs_the_consumers_in_threads_with_a_pool_of_their_own
    seen = Queue.new
    writer = stream_class
    stream_class(writer.stream_name, group: :billing, concurrency: 2) { define_method(:perform) { |event| seen << event[:n] } }

    runner = Async.start(block: 0.2, claim_every: 0.2, consumer: "async")

    wait_until { runner.workers.size == 2 }

    writer.append(n: 1)

    assert_equal [1], take(seen)
    refute_same Ndb::Streams.client, runner.client
    assert_equal 3, runner.client.pool.size
    assert(runner.workers.all? { |worker| worker.group.stream.client.equal?(runner.client) })

    Async.stop(10)

    assert runner.stopped?
    assert_nil Async.runner
  end

  def test_an_app_with_no_consumer_starts_nothing_and_says_nothing
    stream_class

    runner = Async.start(block: 0.2, consumer: "async")

    wait_until { runner.workers.empty? && runner.started? }

    assert_nil runner.client
    refute_match(/no consumer class/, @log.string)
  end

  def test_a_thread_that_ends_starts_again
    seen = Queue.new
    writer = stream_class
    stream_class(writer.stream_name, group: :billing) { define_method(:perform) { |event| seen << event[:n] } }

    runner = Async.start(block: 0.2, claim_every: 0.2, consumer: "async")

    # The group is made at "$" by the first thread: the kill comes after
    # it, or the group of the new thread starts after the entry.
    wait_until { runner.started? }

    thread = Thread.list.find { |t| t.name == "ndb-streams-async:0" }
    thread.kill
    thread.join

    writer.append(n: 1)

    assert_equal [1], take(seen)
  end

  def test_the_waits_are_longer_than_in_the_tests
    assert_equal 5, Ndb::Streams::Runner::BLOCK
    assert_equal 5, Ndb::Streams::Runner::DUE_EVERY
  end
end
