# frozen_string_literal: true

require "test_helper"

# The daemon answers 100 rows to a search or an aggregate with no limit. A
# relation with no limit, offset, page or cursor loads every record, and a
# grouped aggregate gives every group.
class AllPagesTest < Minitest::Test
  def setup
    @item = model do
      attribute :g, :integer
      attribute :n, :integer
    end

    @item.create!((1..1250).map { |i| { _id: format("i%04d", i), g: i % 300, n: i } })
  end

  def test_a_relation_with_no_limit_loads_every_record
    assert_equal 1250, @item.all.to_a.size
    assert_equal 1250, @item.ids.size
    assert_equal 1250, @item.pluck(:n).size
    assert_equal 10, @item.limit(10).to_a.size
  end

  def test_a_grouped_aggregate_gives_every_group
    counts = @item.group(:g).count

    assert_equal 300, counts.size
    assert_equal 1250, counts.values.sum
  end
end
