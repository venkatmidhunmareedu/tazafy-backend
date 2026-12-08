-- Dev seed: one merchant plus the catalog ported from the Supabase seed.sql
-- (and migrations 0006/0007). Idempotent: guarded by name / (merchant, category, name).

insert into merchants (name)
select 'Tazafy Store'
where not exists (select 1 from merchants where name = 'Tazafy Store');

insert into products (merchant_id, category, name, description, price, unit, stock_qty, is_active, image_url)
select (select id from merchants where name = 'Tazafy Store' order by created_at limit 1),
       v.category, v.name, v.description, v.price, v.unit, v.stock_qty, v.is_active, v.image_url
from (values
  ('vegetables', 'Desi Tomatoes', 'Hand-sorted, harvested this morning.', 28, '1 kg', 40, true, 'https://images.unsplash.com/photo-1546094096-0df4bcaaa337?w=400&h=400&fit=crop&q=80&auto=format'),
  ('vegetables', 'Red Onions', 'Firm and fresh, great for everyday cooking.', 32, '1 kg', 35, true, 'https://images.unsplash.com/photo-1618512496248-a07fe83aa8cb?w=400&h=400&fit=crop&q=80&auto=format'),
  ('vegetables', 'Green Chillies', 'Bright and spicy, freshly harvested.', 18, '200 g', 25, true, 'https://images.pexels.com/photos/48840/pexels-photo-48840.jpeg?cs=srgb&fm=jpg&w=400&h=400&fit=crop'),
  ('vegetables', 'Coriander & Mint Bunch', 'Tied fresh, great for chutneys.', 15, '1 bunch (200g)', 30, true, 'https://images.pexels.com/photos/10048317/pexels-photo-10048317.jpeg?cs=srgb&fm=jpg&w=400&h=400&fit=crop'),
  ('vegetables', 'Ginger & Garlic Combo', 'Aromatic, peeled and unpeeled.', 25, '250 g combo', 20, true, 'https://images.pexels.com/photos/7615480/pexels-photo-7615480.jpeg?cs=srgb&fm=jpg&w=400&h=400&fit=crop'),
  ('fruits', 'Village Guavas', 'Sweet and crisp, orchard-picked.', 35, '500 g', 18, true, 'https://images.unsplash.com/photo-1536511132770-e5058c7e8c46?w=400&h=400&fit=crop&q=80&auto=format'),
  ('fruits', 'Desi Lemons', 'Juicy, high-yield local lemons.', 12, '4 pcs', 50, true, 'https://images.pexels.com/photos/1414110/pexels-photo-1414110.jpeg?cs=srgb&fm=jpg&w=400&h=400&fit=crop'),
  ('fruits', 'Bananas', 'Ripe and ready to eat.', 40, '1 dozen', 22, true, 'https://images.unsplash.com/photo-1571771894821-ce9b6c11b08e?w=400&h=400&fit=crop&q=80&auto=format'),
  ('fruits', 'Papaya', 'Ripe, sweet, farm fresh.', 30, '1 pc', 15, true, 'https://images.unsplash.com/photo-1617112848923-cc2234396a8d?w=400&h=400&fit=crop&q=80&auto=format'),
  ('dairy', 'Buffalo Fresh Milk', 'Pure, unadulterated, delivered same-day.', 62, '1 litre', 20, true, 'https://images.unsplash.com/photo-1550583724-b2692b85b150?w=400&h=400&fit=crop&q=80&auto=format'),
  ('dairy', 'Curd', 'Thick and fresh, made daily.', 40, '500 g', 18, true, 'https://images.unsplash.com/photo-1571212515416-fef01fc43637?w=400&h=400&fit=crop&q=80&auto=format'),
  ('dairy', 'Paneer', 'Soft and fresh, cut to order.', 90, '250 g', 10, true, 'https://images.unsplash.com/photo-1631452180519-c014fe946bc7?w=400&h=400&fit=crop&q=80&auto=format'),
  ('staples', 'Wheat Atta', 'Stone-ground, chemical-free.', 55, '1 kg', 30, true, 'https://images.pexels.com/photos/6287581/pexels-photo-6287581.jpeg?cs=srgb&fm=jpg&w=400&h=400&fit=crop'),
  ('staples', 'Toor Dal', 'Cleaned and sorted.', 145, '1 kg', 20, true, 'https://images.pexels.com/photos/28110938/pexels-photo-28110938.jpeg?cs=srgb&fm=jpg&w=400&h=400&fit=crop'),
  ('staples', 'Sona Masoori Rice', 'Everyday cooking rice.', 68, '1 kg', 25, true, 'https://images.unsplash.com/photo-1586201375761-83865001e31c?w=400&h=400&fit=crop&q=80&auto=format'),
  ('spices', 'Turmeric Powder', 'Pure, no additives.', 45, '200 g', 15, true, 'https://images.pexels.com/photos/6220710/pexels-photo-6220710.jpeg?cs=srgb&fm=jpg&w=400&h=400&fit=crop'),
  ('spices', 'Red Chilli Powder', 'Medium spice, vibrant colour.', 60, '200 g', 12, true, 'https://images.pexels.com/photos/33440714/pexels-photo-33440714.jpeg?cs=srgb&fm=jpg&w=400&h=400&fit=crop'),
  ('snacks', 'Murukku', 'Crunchy, made fresh weekly.', 35, '250 g', 20, true, 'https://images.pexels.com/photos/7496245/pexels-photo-7496245.jpeg?cs=srgb&fm=jpg&w=400&h=400&fit=crop'),
  ('snacks', 'Tea Powder', 'Strong and aromatic.', 55, '250 g', 25, true, 'https://images.unsplash.com/photo-1576092768241-dec231879fc3?w=400&h=400&fit=crop&q=80&auto=format'),
  ('personal-care', 'Bathing Soap', 'Everyday use, gentle formula.', 30, '1 bar', 40, true, 'https://images.pexels.com/photos/10853708/pexels-photo-10853708.jpeg?cs=srgb&fm=jpg&w=400&h=400&fit=crop'),
  ('personal-care', 'Toothpaste', 'Family pack.', 65, '150 g', 30, true, 'https://images.pexels.com/photos/5613566/pexels-photo-5613566.jpeg?cs=srgb&fm=jpg&w=400&h=400&fit=crop'),
  ('household', 'Incense Sticks', 'For daily pooja.', 25, '1 pack', 35, true, 'https://images.pexels.com/photos/7303274/pexels-photo-7303274.jpeg?cs=srgb&fm=jpg&w=400&h=400&fit=crop'),
  ('household', 'Cotton Wicks', 'For diyas and pooja.', 15, '1 pack', 40, true, 'https://images.pexels.com/photos/13689170/pexels-photo-13689170.jpeg?cs=srgb&fm=jpg&w=400&h=400&fit=crop'),
  ('vegetables', 'Fresh Spinach', 'Tender leaves, washed and bunched.', 20, '1 bunch (250g)', 25, true, 'https://images.unsplash.com/photo-1557648493-6e5f8afda63d?w=400&h=400&fit=crop&q=80&auto=format'),
  ('vegetables', 'Farm Carrots', 'Crunchy and sweet, orange all the way through.', 30, '500 g', 30, true, 'https://images.unsplash.com/photo-1447175008436-054170c2e979?w=400&h=400&fit=crop&q=80&auto=format'),
  ('vegetables', 'Fresh Cucumber', 'Crisp and cool, great for salads.', 22, '500 g', 28, true, 'https://images.unsplash.com/photo-1587313170527-446f86d0c3d9?w=400&h=400&fit=crop&q=80&auto=format'),
  ('vegetables', 'Cauliflower', 'Firm white florets, harvested fresh.', 28, '1 pc (~600g)', 16, true, 'https://images.unsplash.com/photo-1697298987002-f7b39ea574cd?w=400&h=400&fit=crop&q=80&auto=format'),
  ('fruits', 'Watermelon', 'Juicy and sweet, perfect for summer.', 45, '1 pc (~2kg)', 12, true, 'https://images.unsplash.com/photo-1581074817932-af423ba4566e?w=400&h=400&fit=crop&q=80&auto=format'),
  ('fruits', 'Pomegranate', 'Ruby-red seeds, rich and tangy.', 55, '500 g', 20, true, 'https://images.unsplash.com/photo-1574709755254-fcd942d09d5a?w=400&h=400&fit=crop&q=80&auto=format'),
  ('staples', 'Basmati Rice', 'Long-grain, aromatic, festival quality.', 120, '1 kg', 22, true, 'https://images.unsplash.com/photo-1536304993881-ff6e9eefa2a6?w=400&h=400&fit=crop&q=80&auto=format'),
  ('staples', 'Sunflower Cooking Oil', 'Light, refined, everyday cooking oil.', 145, '1 litre', 18, true, 'https://images.unsplash.com/photo-1552592074-ea7a91b851b3?w=400&h=400&fit=crop&q=80&auto=format'),
  ('personal-care', 'Detergent Bar', 'Tough on stains, gentle on hands.', 35, '1 bar (250g)', 30, true, 'https://images.pexels.com/photos/6690177/pexels-photo-6690177.jpeg?cs=srgb&dl=pexels-tara-winstead-6690177.jpg&fm=jpg&w=400&h=400&fit=crop'),
  ('household', 'Mosquito Coil', 'Long-burning, keeps evenings bite-free.', 20, '1 pack (10 coils)', 40, true, 'https://images.pexels.com/photos/35523936/pexels-photo-35523936.jpeg?cs=srgb&dl=pexels-tanhatamannasyed-35523936.jpg&fm=jpg&w=400&h=400&fit=crop')
) as v(category, name, description, price, unit, stock_qty, is_active, image_url)
where not exists (
  select 1 from products p
  where p.merchant_id = (select id from merchants where name = 'Tazafy Store' order by created_at limit 1)
    and p.category = v.category and p.name = v.name
);
