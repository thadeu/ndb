/**
 * @ndbcorp/offline: the ndb query language on the device. See
 * docs/dev/clients/offline.md and .plans/milestones/m35-offline.md.
 */

export default class Ndb {
  readonly name: string

  constructor(name: string) {
    if (!name) {
      throw new TypeError('ndb offline: the database needs a name')
    }

    this.name = name
  }
}
