# frozen_string_literal: true

require "test_helper"

# page(count: N) counts up to N: over it, total is N and total_relation is
# "gte". page(count: true) is exact ("eq").
class CountCapTest < Minitest::Test
  def setup
    @items = client.collection(NdbTestHelpers.next_name)
    @items.insert((1..20).map { |i| { _id: format("i%02d", i), n: i } })
  end

  def test_a_count_up_to_a_number
    page = @items.query.limit(1).page(count: 5)

    assert_equal [5, "gte"], [page.total, page.total_relation]

    page = @items.query.limit(1).page(count: true)

    assert_equal [20, "eq"], [page.total, page.total_relation]
  end
end
