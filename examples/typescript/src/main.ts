import { Store } from "./store/index.js";
import { Cart } from "./components/Cart";

export function main(): string {
  const store = new Store();
  store.add({ id: "book", price: 42 });
  return String(Cart({ store }));
}

main();
