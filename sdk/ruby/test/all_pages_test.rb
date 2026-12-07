# frozen_string_literal: true

require "test_helper"

# The daemon answers 100 rows to a search with no limit. all with no limit
# follows the cursor to the last row; with a limit it is one page.
class AllPagesTest < Minitest::Test
  def setup
    @items = client.collection(NdbTestHelpers.next_name)
    @items.insert((1..1250).map { |i| { _id: format("i%04d", i), n: i } })
  end

  def test_all_with_no_limit_reads_every_page
    assert_equal 1250, @items.query.all.size
    assert_equal 1250, @items.query.sort(n: 1).each.count
    assert_equal 10, @items.query.limit(10).all.size
  end
end
