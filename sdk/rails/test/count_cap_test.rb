# frozen_string_literal: true

require "test_helper"

# count(up_to: N) counts up to N; search with "count" => N gives the
# relation of the total.
class CountCapTest < Minitest::Test
  def setup
    @item = model do
      attribute :n, :integer
    end

    @item.create!((1..20).map { |i| { _id: format("i%02d", i), n: i } })
  end

  def test_count_up_to_a_number
    assert_equal 5, @item.all.count(up_to: 5)
    assert_equal 20, @item.all.count(up_to: 100)
    assert_equal 20, @item.all.count
  end

  def test_search_gives_the_relation_of_the_total
    result = @item.search("limit" => 1, "count" => 5)

    assert_equal [5, "gte"], [result.total, result.total_relation]
  end
end
