import { storeContract } from './store.contract.js'
import { stores } from './stores.js'

for (const [name, make] of stores) {
  storeContract(name, make)
}
