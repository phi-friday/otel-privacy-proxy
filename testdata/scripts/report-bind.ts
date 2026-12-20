import { Server } from 'node:https'; // noqa: MNT104 -- Bun runs this preload for its side effects.

Server.prototype.listen = function (port?: unknown, host?: unknown) {
  console.log(JSON.stringify([port, host]));
  return this;
};
