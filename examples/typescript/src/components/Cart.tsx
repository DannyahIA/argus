import { Store, formatPrice } from "../store";

export const Cart = ({ store }: { store: Store }) => {
  const label = formatPrice(store.total());
  return (
    <section>
      <h2>Cart</h2>
      <p>{label}</p>
    </section>
  );
};
