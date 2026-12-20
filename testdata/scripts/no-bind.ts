import { Server } from 'node:http'; // noqa: MNT104 -- Bun runs this preload for its side effects.

Server.prototype.listen = function () {
  return this;
};
