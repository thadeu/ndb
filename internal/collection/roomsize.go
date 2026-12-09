package collection

// sizeOf is the size of the documents of an insert, for waitRoom.
func sizeOf(docs [][]byte) int64 {
	var n int64

	for _, d := range docs {
		n += int64(len(d))
	}

	return n
}

// txSize is the size of the documents of a transaction, for waitRoom.
func txSize(ops []TxOp) int64 {
	var n int64

	for _, op := range ops {
		n += int64(len(op.Doc))
	}

	return n
}
