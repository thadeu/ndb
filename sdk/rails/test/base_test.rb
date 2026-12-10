# frozen_string_literal: true

require "test_helper"

class ApplicationRecord < Ndb::Record
  self.abstract_class = true
end

class Post < ApplicationRecord
  attribute :status, :string, index: true
  attribute :dnis, :string, unique: true
  attribute :duration, :integer
  attribute :created_at, :datetime
end

class Comment < ApplicationRecord; end

class BaseTest < Minitest::Test
  def test_collection_name_follows_rails_naming
    assert_equal "posts", Post.collection_name
    assert_equal "comments", Comment.collection_name
  end

  def test_collection_name_can_be_overridden
    klass = Class.new(Post)
    klass.collection_name = "calls"

    assert_equal "calls", klass.collection_name
  end

  def test_abstract_class_is_not_inherited
    assert_predicate ApplicationRecord, :abstract_class?
    refute_predicate Post, :abstract_class?
  end

  def test_primary_key
    assert_equal "_id", Post.primary_key
    assert_equal "_id", Comment.primary_key
    assert_includes Post.attribute_names, "_id"
  end

  def test_expires_option_sets_the_expires_field
    klass = Class.new(Post) { attribute :expires_at, :datetime, expires: true }

    assert_equal "expires_at", klass.collection_definition["expires_field"]
    assert_nil Post.collection_definition["expires_field"]
  end

  def test_ttl_is_sent_as_seconds_and_inherited
    klass = Class.new(Post) do
      attribute :ts, :datetime, time: true
      ttl 24.hours
    end

    assert_equal "86400s", klass.collection_definition["ttl"]
    assert_equal "86400s", Class.new(klass).collection_definition["ttl"]
    assert_nil Post.collection_definition["ttl"]
  end

  def test_ttl_in_months_and_as_text
    months = Class.new(Post) { ttl 6.months }
    years = Class.new(Post) { ttl 1.year }
    text = Class.new(Post) { ttl "30d" }

    assert_equal "6mo", months.collection_definition["ttl"]
    assert_equal "12mo", years.collection_definition["ttl"]
    assert_equal "30d", text.collection_definition["ttl"]
  end

  def test_collection_definition
    assert_equal({ "indexes" => %w[created_at updated_at status], "unique" => ["dnis"] }, Post.collection_definition)
  end

  def test_time_option_sets_the_collection_time_field
    klass = Class.new(Post) { attribute :ts, :datetime, time: true }

    assert_equal "ts", klass.collection_definition["time"]
    assert_nil Post.collection_definition["time"]
  end

  def test_source_makes_a_direct_collection
    klass = Class.new(Post) { source "/data/calls/**/*.ndjson" }

    assert_equal "direct", klass.collection_definition["write"]
    assert_equal "/data/calls/**/*.ndjson", klass.collection_definition["path"]
  end

  def test_attribute_casting_and_active_model_api
    post = Post.new(_id: "c1", duration: "42", created_at: "2026-11-01T10:00:00Z")

    assert_equal 42, post.duration
    assert_kind_of Time, post.created_at
    assert_equal "post", Post.model_name.param_key
    assert_nil post.to_key
    assert_equal "c1", post.id
  end

  def test_as_json_has_the_id
    json = Post.new(_id: "c1", status: "x").as_json

    assert_equal "c1", json["_id"]
  end

  def test_id_is_an_alias_of_the_primary_key
    post = Post.new(_id: "c1")

    assert_equal "c1", post.id

    post.id = "c2"

    assert_equal "c2", post._id
  end

  def test_the_primary_key_dsl_is_gone
    refute_respond_to Post, :primary_key=
    assert_raises(ArgumentError) { Post.primary_key(:call_id) }
  end

  def test_ensure_collection_declares_the_definition
    klass = model do
      attribute :a, :string, index: true
    end

    klass.ensure_collection!

    stored = client.collections.find { |c| c["name"] == klass.collection_name }

    assert_equal %w[a created_at updated_at], stored["indexes"].sort
  end
end
