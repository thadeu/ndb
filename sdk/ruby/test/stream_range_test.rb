# frozen_string_literal: true

require "test_helper"

# The daemon answers 100 rows to a search with no limit. A range or a
# rev_range with no count gives every entry, as XRANGE with no COUNT.
class StreamRangeTest < Minitest::Test
  def setup
    @stream = client.stream(NdbTestHelpers.next_name)
    @stream.append_many((0...1250).map { |i| { order: i } })
  end

  def test_a_range_with_no_count_gives_every_entry
    all = @stream.range

    assert_equal 1250, all.size
    assert_equal [0, 1249], [all.first.doc["order"], all.last.doc["order"]]

    rev = @stream.rev_range

    assert_equal 1250, rev.size
    assert_equal 1249, rev.first.doc["order"]
    assert_equal 5, @stream.range(count: 5).size
  end
end
