import Ndb from '@ndbcorp/offline'
import { ExpoSqliteStore } from '@ndbcorp/offline/expo-sqlite'
import { NdbProvider, useAggregate, useSearch } from '@ndbcorp/offline/react'
import * as SQLite from 'expo-sqlite'
import { useState } from 'react'
import { Button, FlatList, Pressable, SafeAreaView, StyleSheet, Text, TextInput, View } from 'react-native'

const db = new Ndb('todos-example', { store: new ExpoSqliteStore(SQLite) })

const todos = db.collection('todos', { time: 'at', indexes: ['done'] })

interface Todo {
  _id: string
  title: string
  done: boolean
  at: string
}

function NewTodo() {
  const [title, setTitle] = useState('')

  async function add() {
    if (!title.trim()) {
      return
    }

    await todos.insert({ title: title.trim(), done: false, at: new Date().toISOString() })
    setTitle('')
  }

  return (
    <View style={styles.row}>
      <TextInput
        style={styles.input}
        value={title}
        onChangeText={setTitle}
        onSubmitEditing={add}
        placeholder="What to do?"
      />

      <Button title="Add" onPress={add} />
    </View>
  )
}

function TodoRow(props: { todo: Todo }) {
  const { todo } = props
  const titleStyle = todo.done ? [styles.title, styles.done] : styles.title

  function toggle() {
    void todos.update(todo._id, { $set: { done: !todo.done } })
  }

  function remove() {
    void todos.delete(todo._id)
  }

  return (
    <Pressable style={styles.row} onPress={toggle} onLongPress={remove}>
      <Text style={titleStyle}>{todo.title}</Text>
    </Pressable>
  )
}

function Summary() {
  const { rows } = useAggregate<{ _id: boolean; n: number }>(todos, [{ $group: { _id: '$done', n: { $count: {} } } }])

  const open = rows.find((r) => r._id === false)?.n ?? 0
  const closed = rows.find((r) => r._id === true)?.n ?? 0

  return <Text style={styles.summary}>{open + ' open, ' + closed + ' done'}</Text>
}

function Todos() {
  const { rows, loading } = useSearch<Todo>(todos, { sort: { done: 1, at: -1 } })

  if (loading) {
    return <Text>Loading…</Text>
  }

  return (
    <FlatList
      data={rows}
      keyExtractor={(t) => t._id}
      renderItem={({ item }) => <TodoRow todo={item} />}
    />
  )
}

export default function App() {
  return (
    <NdbProvider db={db}>
      <SafeAreaView style={styles.screen}>
        <NewTodo />

        <Summary />

        <Todos />
      </SafeAreaView>
    </NdbProvider>
  )
}

const styles = StyleSheet.create({
  screen: { flex: 1, padding: 16 },
  row: { flexDirection: 'row', alignItems: 'center', gap: 8, paddingVertical: 10 },
  input: { flex: 1, borderWidth: 1, borderColor: '#ccc', borderRadius: 6, padding: 8 },
  title: { fontSize: 16 },
  done: { textDecorationLine: 'line-through', color: '#999' },
  summary: { color: '#666', marginVertical: 8 },
})
